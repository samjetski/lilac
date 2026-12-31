// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin && cgo

package secrets

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <CoreFoundation/CoreFoundation.h>
#include <stdlib.h>
#include <sys/stat.h>
#include <unistd.h>

static int console_user(void) {
 struct stat s;
 return stat("/dev/console", &s)==0 && s.st_uid==getuid() && getuid()==geteuid();
}

static OSStatus item_query(SecKeychainRef keychain, int op, const char *service, const char *account,
                    const void *value, long length, void **out, long *outlen, int allowUI) {
 CFMutableDictionaryRef q=CFDictionaryCreateMutable(NULL,0,&kCFTypeDictionaryKeyCallBacks,&kCFTypeDictionaryValueCallBacks);
 CFStringRef s=CFStringCreateWithCString(NULL,service,kCFStringEncodingUTF8);
 CFStringRef a=CFStringCreateWithCString(NULL,account,kCFStringEncodingUTF8);
 CFDictionarySetValue(q,kSecClass,kSecClassGenericPassword);
 CFDictionarySetValue(q,kSecAttrService,s);
 CFDictionarySetValue(q,kSecAttrAccount,a);
 CFDictionarySetValue(q,kSecUseAuthenticationUI,allowUI ? kSecUseAuthenticationUIAllow : kSecUseAuthenticationUIFail);
 if(keychain) {
  const void *keys[]={keychain};
  CFArrayRef scope=CFArrayCreate(NULL,keys,1,&kCFTypeArrayCallBacks);
  CFDictionarySetValue(q,kSecMatchSearchList,scope);
  CFRelease(scope);
 }
 OSStatus status;
 if(op==0) {
  CFDictionarySetValue(q,kSecReturnData,kCFBooleanTrue);
  CFDictionarySetValue(q,kSecMatchLimit,kSecMatchLimitOne);
  CFTypeRef result=NULL;
  status=SecItemCopyMatching(q,&result);
  if(status==errSecSuccess && result) {
   *outlen=CFDataGetLength((CFDataRef)result);
   *out=malloc(*outlen ? *outlen : 1);
   if(!*out) status=errSecAllocate;
   else CFDataGetBytes((CFDataRef)result,CFRangeMake(0,*outlen),*out);
  }
  if(result) CFRelease(result);
 } else if(op==2) status=SecItemDelete(q);
 else {
  CFDataRef data=CFDataCreate(NULL,value,length);
  CFMutableDictionaryRef update=CFDictionaryCreateMutable(NULL,0,&kCFTypeDictionaryKeyCallBacks,&kCFTypeDictionaryValueCallBacks);
  CFDictionarySetValue(update,kSecValueData,data);
  status=SecItemUpdate(q,update);
   if(status==errSecItemNotFound) {
    if(keychain) {
     CFDictionaryRemoveValue(q,kSecMatchSearchList);
     CFDictionarySetValue(q,kSecUseKeychain,keychain);
    }
    CFDictionarySetValue(q,kSecValueData,data);
    status=SecItemAdd(q,NULL);
    // A concurrent insertion is reported rather than updating an unscoped query.
  }
  CFRelease(update); CFRelease(data);
 }
 CFRelease(s); CFRelease(a); CFRelease(q);
 return status;
}

// The query-level UI option alone does not suppress legacy file-keychain unlock
// prompts in a desktop session. Scope the process-wide guard to this native call.
static OSStatus item(SecKeychainRef keychain, int op, const char *service, const char *account,
                     const void *value, long length, void **out, long *outlen, int allowUI) {
 Boolean previous;
 OSStatus status=SecKeychainGetUserInteractionAllowed(&previous);
 if(status!=errSecSuccess) return status;
 status=SecKeychainSetUserInteractionAllowed(allowUI ? true : false);
 if(status!=errSecSuccess) return status;
 status=item_query(keychain,op,service,account,value,length,out,outlen,allowUI);
 OSStatus restored=SecKeychainSetUserInteractionAllowed(previous);
 return restored!=errSecSuccess ? restored : status;
}
static void clear_value(void *p, long n) {
 if(p) { volatile unsigned char *b=p; while(n-- > 0) *b++=0; free(p); }
}
*/
import "C"
import (
	"context"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

type keychain struct {
	handle C.SecKeychainRef
	query  func(context.Context, Ref, int, []byte, bool) ([]byte, error)
}

// Serialize save/set/query/restore, including explicit authorization, so
// background queries cannot run while authorization has interaction enabled.
var keychainQueryMu sync.Mutex

// Open selects the native store; availability is established by an operation.
func Open() (Store, error) { return keychain{}, nil }
func keychainError(status C.OSStatus) error {
	switch status {
	case C.errSecSuccess:
		return nil
	case C.errSecItemNotFound:
		return &SecurityStatusError{Code: int(status), kind: ErrNotFound}
	case C.errSecInteractionNotAllowed, C.errSecAuthFailed, C.errSecUserCanceled, C.errSecInteractionRequired:
		return &SecurityStatusError{Code: int(status), kind: ErrLocked}
	default:
		return &SecurityStatusError{Code: int(status)}
	}
}
func (k keychain) run(ctx context.Context, r Ref, op int, v []byte, allowUI bool) ([]byte, error) {
	if e := check(ctx, r); e != nil {
		return nil, e
	}
	if k.query != nil {
		return k.query(ctx, r, op, v, allowUI)
	}
	s, a := C.CString(r.Service), C.CString(r.Account)
	defer C.free(unsafe.Pointer(s))
	defer C.free(unsafe.Pointer(a))
	var p unsafe.Pointer
	if len(v) > 0 {
		p = unsafe.Pointer(&v[0])
	}
	var out unsafe.Pointer
	var n C.long
	keychainQueryMu.Lock()
	defer keychainQueryMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ui := C.int(0)
	if allowUI {
		ui = 1
	}
	status := C.item(k.handle, C.int(op), s, a, p, C.long(len(v)), &out, &n, ui)
	if out != nil {
		defer C.clear_value(out, n)
	}
	if e := keychainError(status); e != nil {
		return nil, e
	}
	if op == 0 {
		return C.GoBytes(out, C.int(n)), nil
	}
	return nil, nil
}
func (s keychain) Get(c context.Context, r Ref) ([]byte, error) { return s.run(c, r, 0, nil, false) }
func (s keychain) Put(c context.Context, r Ref, v []byte) error {
	_, e := s.run(c, r, 1, v, false)
	return e
}
func (s keychain) Delete(c context.Context, r Ref) error {
	_, e := s.run(c, r, 2, nil, false)
	return e
}

func consoleUser() bool { return C.console_user() != 0 }
func setupForeground() bool {
	group, err := unix.IoctlGetInt(int(os.Stdin.Fd()), unix.TIOCGPGRP)
	return err == nil && group == unix.Getpgrp() && CheckAuthorizationDesktop() == nil
}

func (k keychain) ReadWithUI(ctx context.Context, ref Ref) ([]byte, error) {
	if !setupForeground() {
		return nil, ErrLocked
	}
	return k.run(ctx, ref, 0, nil, true)
}
func authorizeNative(ctx context.Context, ref Ref) error { return (keychain{}).authorize(ctx, ref) }
func (k keychain) authorize(ctx context.Context, ref Ref) error {
	value, err := k.run(ctx, ref, 0, nil, true)
	clear(value)
	return err
}
