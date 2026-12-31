// SPDX-License-Identifier: GPL-3.0-or-later

//go:build e2e && darwin && cgo

package main

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <CoreFoundation/CoreFoundation.h>
#include <stdlib.h>
#include <string.h>
#include <limits.h>

// CopySearchList can reuse a 30-second process cache. Switching the process's
// preference-domain selector away and back forces a reload using public APIs.
// This does NOT set any domain's default keychain or search list. Every actual
// mutation below targets the user domain, never the common/system domains.
static OSStatus refresh_user(void) {
 OSStatus s=SecKeychainSetPreferenceDomain(kSecPreferencesDomainCommon);
 if(!s)s=SecKeychainSetPreferenceDomain(kSecPreferencesDomainUser);
 return s;
}
static OSStatus current_list(CFArrayRef *out) {
 OSStatus s=refresh_user();
 return s ? s : SecKeychainCopyDomainSearchList(kSecPreferencesDomainUser,out);
}
static OSStatus path_of(SecKeychainRef k, CFStringRef *out) {
 char p[PATH_MAX]; UInt32 n=sizeof(p);
 OSStatus s=SecKeychainGetPath(k,&n,p);
 if(!s) *out=CFStringCreateWithCString(NULL,p,kCFStringEncodingUTF8);
 return s;
}
static OSStatus paths_of(CFArrayRef list, CFArrayRef *out) {
 CFMutableArrayRef paths=CFArrayCreateMutable(NULL,0,&kCFTypeArrayCallBacks);
 OSStatus s=0;
 for(CFIndex i=0;!s && i<CFArrayGetCount(list);i++) {
  CFStringRef p=NULL; s=path_of((SecKeychainRef)CFArrayGetValueAtIndex(list,i),&p);
  if(!s){CFArrayAppendValue(paths,p);CFRelease(p);}
 }
 if(s) CFRelease(paths); else *out=paths;
 return s;
}
static OSStatus snapshot(CFStringRef *def, CFArrayRef *paths) {
 SecKeychainRef k=NULL; CFArrayRef list=NULL;
 OSStatus s=refresh_user();if(s)return s;
 s=SecKeychainCopyDomainDefault(kSecPreferencesDomainUser,&k);
 if(s && s!=errSecNoDefaultKeychain)return s;
 if(k){s=path_of(k,def);CFRelease(k);if(s)return s;}
 else *def=CFStringCreateWithCString(NULL,"",kCFStringEncodingUTF8);
 s=SecKeychainCopyDomainSearchList(kSecPreferencesDomainUser,&list);
 if(!s){s=paths_of(list,paths);CFRelease(list);}
 if(s){CFRelease(*def);*def=NULL;}
 return s;
}

// Security exposes no atomic compare-and-swap. Re-read immediately before
// writing and preserve every current entry except our exact created path.
static OSStatus edit_list(SecKeychainRef own, int append) {
 CFStringRef target=NULL; CFArrayRef current=NULL, verify=NULL;
 OSStatus s=path_of(own,&target); if(s)return s;
 s=current_list(&current);if(s){CFRelease(target);return s;}
 CFMutableArrayRef next=CFArrayCreateMutable(NULL,0,&kCFTypeArrayCallBacks);
 for(CFIndex i=0;!s && i<CFArrayGetCount(current);i++) {
  SecKeychainRef k=(SecKeychainRef)CFArrayGetValueAtIndex(current,i);
  CFStringRef p=NULL;s=path_of(k,&p);
  if(!s){if(!CFEqual(p,target))CFArrayAppendValue(next,k);CFRelease(p);}
 }
 if(!s && append)CFArrayAppendValue(next,own);
 if(!s && !CFEqual(current,next)) {
  s=current_list(&verify);
  if(!s && !CFEqual(current,verify))s=errSecNotAvailable;
  if(!s)s=SecKeychainSetDomainSearchList(kSecPreferencesDomainUser,next);
 }
 if(verify)CFRelease(verify);
 CFRelease(next);CFRelease(current);CFRelease(target);return s;
}

static OSStatus check_metadata(CFStringRef beforeDef, CFArrayRef beforeList,
                              SecKeychainRef own, int *sameDef, int *restored, int *expected) {
 CFStringRef def=NULL;CFArrayRef paths=NULL;
 OSStatus s=snapshot(&def,&paths);if(s)return s;
 *sameDef=CFEqual(def,beforeDef);*restored=CFEqual(paths,beforeList);
 if(own) {
  CFStringRef p=NULL;s=path_of(own,&p);
  if(!s){
   // Verify exactly one owned entry and unchanged relative order/content
   // of every other user entry; merged implicit entries are never rewritten.
   CFMutableArrayRef others=CFArrayCreateMutableCopy(NULL,0,paths);
   int count=0;
   for(CFIndex i=CFArrayGetCount(others);i>0;i--) {
    if(CFEqual(CFArrayGetValueAtIndex(others,i-1),p)){CFArrayRemoveValueAtIndex(others,i-1);count++;}
   }
   *expected=count==1 && CFEqual(others,beforeList);
   CFRelease(others);CFRelease(p);
  }
 } else *expected=*restored;
 CFRelease(def);CFRelease(paths);return s;
}

static OSStatus delete_owned(SecKeychainRef own) {
 OSStatus s=refresh_user();if(s)return s;
 SecKeychainRef def=NULL;
 s=SecKeychainCopyDomainDefault(kSecPreferencesDomainUser,&def);
 if(s && s!=errSecNoDefaultKeychain)return s;
 if(def) {
  CFStringRef a=NULL,b=NULL;
  s=path_of(def,&a);if(!s)s=path_of(own,&b);
  // If an external actor made the fixture default, deletion would unset it.
  // Refuse rather than change that default or restore an old one.
  if(!s && CFEqual(a,b))s=errSecNotAvailable;
  if(a)CFRelease(a);if(b)CFRelease(b);CFRelease(def);
  if(s)return s;
 }
 return SecKeychainDelete(own);
}

static OSStatus seed(SecKeychainRef k, const char *reader, const char *service,
                     const void *token, UInt32 n) {
 SecTrustedApplicationRef app=NULL;SecAccessRef access=NULL;
 OSStatus s=SecTrustedApplicationCreateFromPath(reader,&app);if(s)return s;
 const void *apps[]={app};
 CFArrayRef trusted=CFArrayCreate(NULL,apps,1,&kCFTypeArrayCallBacks);
 // A non-NULL explicit list avoids the default creator-only ACL. Only the
 // production reader is trusted for decrypt; this fixture is not on that list.
 CFStringRef label=CFStringCreateWithCString(NULL,service,kCFStringEncodingUTF8);
 s=SecAccessCreate(label,trusted,&access);
 if(!s) {
  char account[]="generated";
  SecKeychainAttribute attrs[]={
   {kSecServiceItemAttr,(UInt32)strlen(service),(void*)service},
   {kSecAccountItemAttr,(UInt32)strlen(account),account}
  };
  SecKeychainAttributeList list={2,attrs};
  s=SecKeychainItemCreateFromContent(kSecGenericPasswordItemClass,&list,n,token,k,access,NULL);
 }
 if(access)CFRelease(access);CFRelease(label);CFRelease(trusted);CFRelease(app);return s;
}

static OSStatus scoped_read(const char *path, const char *service, const char *account,
                            int ui, void **out, long *n) {
 OSStatus s=SecKeychainSetUserInteractionAllowed(ui ? 1 : 0);if(s)return s;
 SecKeychainRef k=NULL;s=SecKeychainOpen(path,&k);if(s)return s;
 CFMutableDictionaryRef q=CFDictionaryCreateMutable(NULL,0,&kCFTypeDictionaryKeyCallBacks,&kCFTypeDictionaryValueCallBacks);
 CFStringRef svc=CFStringCreateWithCString(NULL,service,kCFStringEncodingUTF8);
 CFStringRef acct=CFStringCreateWithCString(NULL,account,kCFStringEncodingUTF8);
 const void *keys[]={k};CFArrayRef scope=CFArrayCreate(NULL,keys,1,&kCFTypeArrayCallBacks);
 CFDictionarySetValue(q,kSecClass,kSecClassGenericPassword);
 CFDictionarySetValue(q,kSecAttrService,svc);CFDictionarySetValue(q,kSecAttrAccount,acct);
 CFDictionarySetValue(q,kSecMatchSearchList,scope);
 CFDictionarySetValue(q,kSecReturnData,kCFBooleanTrue);
 CFDictionarySetValue(q,kSecMatchLimit,kSecMatchLimitOne);
 CFDictionarySetValue(q,kSecUseAuthenticationUI,ui ? kSecUseAuthenticationUIAllow : kSecUseAuthenticationUIFail);
 CFTypeRef result=NULL;s=SecItemCopyMatching(q,&result);
 if(!s && result && CFGetTypeID(result)==CFDataGetTypeID()) {
  *n=CFDataGetLength((CFDataRef)result);*out=malloc(*n ? *n : 1);
  if(!*out)s=errSecAllocate;else CFDataGetBytes((CFDataRef)result,CFRangeMake(0,*n),*out);
 } else if(!s)s=errSecInternalComponent;
 if(result)CFRelease(result);
 CFRelease(scope);CFRelease(acct);CFRelease(svc);CFRelease(q);CFRelease(k);return s;
}
static void wipe_free(void *p, long n) { if(p){memset_s(p,n,0,n);free(p);} }
*/
import "C"

import (
	"os"
	"unsafe"
)

type nativeFixture struct {
	handle        C.SecKeychainRef
	beforeDefault C.CFStringRef
	beforeList    C.CFArrayRef
	password      []byte
	closed        bool
	last          response
}

func securityResult(s C.OSStatus) response {
	n := int(s)
	r := response{OK: s == 0, OSStatus: &n}
	if s != 0 {
		switch s {
		case C.errSecInteractionNotAllowed, C.errSecInteractionRequired:
			r.Code = "interaction_denied"
		case C.errSecAuthFailed:
			r.Code = "auth_failed"
		case C.errSecUserCanceled:
			r.Code = "user_canceled"
		case C.errSecItemNotFound:
			r.Code = "not_found"
		default:
			r.Code = "security_failed"
		}
	}
	return r
}

func (f *nativeFixture) metadata(s C.OSStatus) response {
	r := securityResult(s)
	if f.beforeList == 0 {
		return r
	}
	var d, restored, expected C.int
	m := C.check_metadata(f.beforeDefault, f.beforeList, f.handle, &d, &restored, &expected)
	if s == 0 && m != 0 {
		r = securityResult(m)
	}
	db, rb := m == 0 && d != 0, m == 0 && restored != 0
	r.DefaultUnchanged, r.SearchRestored = &db, &rb
	if r.OK && (!db || expected == 0) {
		r.OK = false
		r.Code = "metadata_changed"
	}
	return r
}

func (f *nativeFixture) checkPassword(password []byte) response {
	if f.closed {
		return failure("closed")
	}
	// An already-unlocked keychain can accept any password. Never use NULL
	// as the keychain handle (which would target the default keychain).
	if f.handle == 0 {
		return failure("invalid_reference")
	}
	s := C.SecKeychainLock(f.handle)
	if s == 0 {
		s = C.SecKeychainUnlock(f.handle, C.UInt32(len(password)), unsafe.Pointer(unsafe.SliceData(password)), 1)
	}
	// Restore even after lock/authentication failure, using only our own copy.
	// Restoration failure takes precedence over the candidate's result.
	if restore := C.SecKeychainUnlock(f.handle, C.UInt32(len(f.password)), unsafe.Pointer(unsafe.SliceData(f.password)), 1); restore != 0 {
		r := f.metadata(restore)
		r.Code = "restore_failed"
		return r
	}
	return f.metadata(s)
}

func (f *nativeFixture) command(op string) response {
	if f.closed {
		if op == "cleanup" || op == "status" {
			return f.last
		}
		return failure("closed")
	}
	var s C.OSStatus
	switch op {
	case "lock":
		s = C.SecKeychainLock(f.handle)
	case "unlock":
		s = C.SecKeychainUnlock(f.handle, C.UInt32(len(f.password)), unsafe.Pointer(&f.password[0]), 1)
	case "status":
	case "cleanup":
		if f.handle != 0 {
			s = C.edit_list(f.handle, 0)
			// On detach failure retain the handle/password so cleanup can retry.
			if s != 0 {
				return f.metadata(s)
			}
			s = C.delete_owned(f.handle)
			if s != 0 {
				return f.metadata(s)
			}
			C.CFRelease(C.CFTypeRef(f.handle))
			f.handle = 0
		}
		f.last = f.metadata(s)
		if f.beforeList != 0 {
			C.CFRelease(C.CFTypeRef(f.beforeList))
			f.beforeList = 0
		}
		if f.beforeDefault != 0 {
			C.CFRelease(C.CFTypeRef(f.beforeDefault))
			f.beforeDefault = 0
		}
		clear(f.password)
		f.closed = true
		return f.last
	default:
		return failure("invalid_request")
	}
	return f.metadata(s)
}

func createNative(c config) (fixture, response) {
	f := &nativeFixture{password: append([]byte(nil), c.password...)}
	if s := C.SecKeychainSetUserInteractionAllowed(0); s != 0 {
		clear(f.password)
		return nil, securityResult(s)
	}
	if s := C.snapshot(&f.beforeDefault, &f.beforeList); s != 0 {
		clear(f.password)
		return nil, securityResult(s)
	}
	path, reader, service := C.CString(c.root+"/fixture.keychain-db"), C.CString(c.reader), C.CString(c.service)
	defer C.free(unsafe.Pointer(path))
	defer C.free(unsafe.Pointer(reader))
	defer C.free(unsafe.Pointer(service))
	s := C.SecKeychainCreate(path, C.UInt32(len(c.password)), unsafe.Pointer(&c.password[0]), 0, 0, &f.handle)
	if s == 0 {
		if err := os.Chmod(c.root+"/fixture.keychain-db", 0600); err != nil {
			return f, failure("keychain_permissions_failed")
		}
	}
	if s == 0 {
		s = C.edit_list(f.handle, 1)
	}
	r := f.metadata(s)
	if r.OK {
		r = f.metadata(C.seed(f.handle, reader, service, unsafe.Pointer(&c.token[0]), C.UInt32(len(c.token))))
	}
	return f, r
}

func readNative(path, service, account string, ui bool) response {
	p, s, a := C.CString(path), C.CString(service), C.CString(account)
	defer C.free(unsafe.Pointer(p))
	defer C.free(unsafe.Pointer(s))
	defer C.free(unsafe.Pointer(a))
	var out unsafe.Pointer
	var n C.long
	var allow C.int
	if ui {
		allow = 1
	}
	r := securityResult(C.scoped_read(p, s, a, allow, &out, &n))
	defer C.wipe_free(out, n)
	if r.OK {
		b := C.GoBytes(out, C.int(n))
		r.SHA256 = digest(b)
		clear(b)
	}
	return r
}

func platformAPI() nativeAPI { return nativeAPI{createNative, readNative} }
