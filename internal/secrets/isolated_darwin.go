// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin && cgo

package secrets

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <CoreFoundation/CoreFoundation.h>
#include <stdlib.h>
#include <limits.h>

// Snapshots contain paths only. No item data or access policy is inspected.
static OSStatus kcpath(SecKeychainRef k, CFStringRef *out) {
 char p[PATH_MAX]; UInt32 capacity=sizeof(p);
 OSStatus s=SecKeychainGetPath(k,&capacity,p);
 if(!s) *out=CFStringCreateWithCString(NULL,p,kCFStringEncodingUTF8);
 return s;
}
static OSStatus metadata(CFArrayRef *out) {
 SecKeychainRef def=NULL; CFArrayRef search=NULL;
 OSStatus s=SecKeychainCopyDefault(&def); if(s && s!=errSecNoDefaultKeychain) return s;
 s=SecKeychainCopySearchList(&search); if(s){if(def)CFRelease(def);return s;}
 CFMutableArrayRef paths=CFArrayCreateMutable(NULL,0,&kCFTypeArrayCallBacks);
 CFStringRef path=NULL;
 if(def){s=kcpath(def,&path);if(!s){CFArrayAppendValue(paths,path);CFRelease(path);}}
 else {CFArrayAppendValue(paths,kCFNull);s=0;}
 for(CFIndex i=0;!s && i<CFArrayGetCount(search);i++) {
  s=kcpath((SecKeychainRef)CFArrayGetValueAtIndex(search,i),&path);
  if(!s){CFArrayAppendValue(paths,path);CFRelease(path);}
 }
 if(def)CFRelease(def); CFRelease(search);
 if(s){CFRelease(paths);return s;} *out=paths;return 0;
}
static OSStatus same_metadata(CFArrayRef before) {
 CFArrayRef now=NULL;OSStatus s=metadata(&now);if(s)return s;
 Boolean same=CFEqual(before,now);CFRelease(now);
 return same ? 0 : errSecNotAvailable;
}
// Read-modify-write the current list, never restore an old snapshot. Only the
// exact newly created keychain is removed. Security has no atomic list CAS.
static OSStatus detach_created(SecKeychainRef created) {
 CFStringRef target=NULL; OSStatus s=kcpath(created,&target);if(s)return s;
 CFArrayRef current=NULL;s=SecKeychainCopySearchList(&current);
 if(s){CFRelease(target);return s;}
 CFMutableArrayRef filtered=CFArrayCreateMutableCopy(NULL,0,current);
 for(CFIndex i=CFArrayGetCount(filtered);i>0;i--) {
  CFStringRef p=NULL;s=kcpath((SecKeychainRef)CFArrayGetValueAtIndex(filtered,i-1),&p);
  if(s)break;
  if(CFEqual(p,target))CFArrayRemoveValueAtIndex(filtered,i-1);
  CFRelease(p);
 }
 if(!s && CFArrayGetCount(filtered)!=CFArrayGetCount(current)) {
  CFArrayRef verify=NULL;s=SecKeychainCopySearchList(&verify);
  if(!s && !CFEqual(current,verify)) s=errSecNotAvailable;
  if(verify)CFRelease(verify);
  if(!s)s=SecKeychainSetSearchList(filtered);
 }
 CFRelease(filtered);CFRelease(current);CFRelease(target);return s;
}
*/
import "C"

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"
)

var fixtureMu sync.Mutex

type isolatedKeychain struct {
	keychain
	dir, path   string
	password    []byte
	before      C.CFArrayRef
	interaction C.Boolean
	closed      bool
}

func (f *isolatedKeychain) Get(ctx context.Context, r Ref) ([]byte, error) {
	if f.closed || f.handle == 0 {
		return nil, ErrUnavailable
	}
	return f.keychain.Get(ctx, r)
}
func (f *isolatedKeychain) Put(ctx context.Context, r Ref, v []byte) error {
	if f.closed || f.handle == 0 {
		return ErrUnavailable
	}
	return f.keychain.Put(ctx, r, v)
}
func (f *isolatedKeychain) Delete(ctx context.Context, r Ref) error {
	if f.closed || f.handle == 0 {
		return ErrUnavailable
	}
	return f.keychain.Delete(ctx, r)
}

// OpenIsolated creates a random keychain under an existing explicit parent.
// It disables Security UI process-wide for its lifetime (restoring the previous
// setting on Close), so use only in a standalone probe. It never changes ACLs,
// the default keychain, or any other keychain's lock state.
func OpenIsolated(parent string) (result Isolated, err error) {
	if !filepath.IsAbs(parent) {
		return nil, errors.New("isolated keychain parent must be absolute")
	}
	info, e := os.Stat(parent)
	if e != nil || !info.IsDir() {
		return nil, errors.New("isolated keychain parent must exist")
	}
	parent, e = filepath.EvalSymlinks(parent)
	if e != nil || strings.Contains(parent+"/", "/login.keychain") {
		return nil, errors.New("unsafe isolated keychain parent")
	}
	if !fixtureMu.TryLock() {
		return nil, errors.New("an isolated keychain fixture is already active")
	}
	f := &isolatedKeychain{}
	if e = keychainError(C.SecKeychainGetUserInteractionAllowed(&f.interaction)); e != nil {
		fixtureMu.Unlock()
		return nil, e
	}
	if e = keychainError(C.SecKeychainSetUserInteractionAllowed(0)); e != nil {
		fixtureMu.Unlock()
		return nil, e
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, f.Close())
		}
	}()
	if e = keychainError(C.metadata(&f.before)); e != nil {
		return nil, fmt.Errorf("keychain metadata preflight: %w", e)
	}
	f.dir, e = os.MkdirTemp(parent, "lilac-keychain-")
	if e != nil {
		return nil, errors.New("cannot create isolated keychain directory")
	}
	f.path = filepath.Join(f.dir, "probe.keychain-db")
	var random [32]byte
	if _, e = rand.Read(random[:]); e != nil {
		return nil, errors.New("random source unavailable")
	}
	f.password = make([]byte, hex.EncodedLen(len(random)))
	hex.Encode(f.password, random[:])
	clear(random[:]) // canonical UTF-8, as required by Security
	path := C.CString(f.path)
	defer C.free(unsafe.Pointer(path))
	status := C.SecKeychainCreate(path, C.UInt32(len(f.password)), unsafe.Pointer(&f.password[0]), 0, 0, &f.handle)
	if e = keychainError(status); e != nil {
		return nil, fmt.Errorf("isolated keychain create: %w", e)
	}
	if e = keychainError(C.detach_created(f.handle)); e != nil {
		return nil, fmt.Errorf("isolated keychain search-list detach: %w", e)
	}
	if e = keychainError(C.same_metadata(f.before)); e != nil {
		return nil, fmt.Errorf("keychain metadata changed during creation: %w", e)
	}
	return f, nil
}

func (f *isolatedKeychain) Reopen() error {
	if f.closed || f.handle == 0 {
		return ErrUnavailable
	}
	path := C.CString(f.path)
	defer C.free(unsafe.Pointer(path))
	var handle C.SecKeychainRef
	if e := keychainError(C.SecKeychainOpen(path, &handle)); e != nil {
		return e
	}
	C.CFRelease(C.CFTypeRef(f.handle))
	f.handle = handle
	return keychainError(C.same_metadata(f.before))
}
func (f *isolatedKeychain) Lock() error {
	if f.closed || f.handle == 0 {
		return ErrUnavailable
	}
	return keychainError(C.SecKeychainLock(f.handle))
}
func (f *isolatedKeychain) Unlock() error {
	if f.closed || f.handle == 0 {
		return ErrUnavailable
	}
	return keychainError(C.SecKeychainUnlock(f.handle, C.UInt32(len(f.password)), unsafe.Pointer(&f.password[0]), 1))
}
func (f *isolatedKeychain) Close() (err error) {
	if f.closed {
		return nil
	}
	f.closed = true
	defer fixtureMu.Unlock()
	if f.handle != 0 {
		err = errors.Join(err, keychainError(C.detach_created(f.handle)))
		err = errors.Join(err, keychainError(C.SecKeychainDelete(f.handle)))
		C.CFRelease(C.CFTypeRef(f.handle))
		f.handle = 0
	}
	if f.before != 0 {
		if e := keychainError(C.same_metadata(f.before)); e != nil {
			err = errors.Join(err, fmt.Errorf("default/search metadata differs after fixture cleanup: %w", e))
		}
		C.CFRelease(C.CFTypeRef(f.before))
		f.before = 0
	}
	clear(f.password)
	if f.dir != "" {
		if e := os.RemoveAll(f.dir); e != nil {
			err = errors.Join(err, errors.New("isolated keychain directory cleanup failed"))
		}
	}
	err = errors.Join(err, keychainError(C.SecKeychainSetUserInteractionAllowed(f.interaction)))
	return err
}
