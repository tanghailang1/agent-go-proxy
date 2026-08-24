//go:build cgo && !windows

package main

/*
#cgo darwin LDFLAGS: -ldl
#cgo linux LDFLAGS: -ldl
#include <dlfcn.h>
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>
#include <stdio.h>

typedef int (*grok_login_start_fn)(const uint8_t *, size_t, void **, char **);
typedef int (*grok_login_wait_fn)(void *, char **);
typedef int (*grok_login_cancel_fn)(void *);
typedef void (*grok_session_free_fn)(void *);
typedef void (*grok_string_free_fn)(char *);
typedef int (*grok_token_refresh_fn)(const uint8_t *, size_t, char **);
typedef const char *(*grok_last_error_fn)(void);

static void *grok_bridge_handle;
static grok_login_start_fn grok_bridge_login_start;
static grok_login_wait_fn grok_bridge_login_wait;
static grok_login_cancel_fn grok_bridge_login_cancel;
static grok_session_free_fn grok_bridge_session_free;
static grok_string_free_fn grok_bridge_string_free;
static grok_token_refresh_fn grok_bridge_token_refresh;
static grok_last_error_fn grok_bridge_last_error;
static char grok_bridge_error[1024];

static int grok_bridge_symbol(void **out, const char *name) {
    *out = dlsym(grok_bridge_handle, name);
    if (*out == NULL) {
        snprintf(grok_bridge_error, sizeof(grok_bridge_error), "missing Grok Bridge symbol: %s", name);
        return 0;
    }
    return 1;
}

static int grok_bridge_load(const char *path) {
    if (grok_bridge_handle != NULL) return 0;
    grok_bridge_handle = dlopen(path, RTLD_NOW | RTLD_LOCAL);
    if (grok_bridge_handle == NULL) {
        snprintf(grok_bridge_error, sizeof(grok_bridge_error), "dlopen failed: %s", dlerror());
        return 1;
    }
    if (!grok_bridge_symbol((void **)&grok_bridge_login_start, "grok_bridge_login_start") ||
        !grok_bridge_symbol((void **)&grok_bridge_login_wait, "grok_bridge_login_wait") ||
        !grok_bridge_symbol((void **)&grok_bridge_login_cancel, "grok_bridge_login_cancel") ||
        !grok_bridge_symbol((void **)&grok_bridge_session_free, "grok_bridge_login_session_free") ||
        !grok_bridge_symbol((void **)&grok_bridge_string_free, "grok_bridge_string_free") ||
        !grok_bridge_symbol((void **)&grok_bridge_token_refresh, "grok_bridge_token_refresh") ||
        !grok_bridge_symbol((void **)&grok_bridge_last_error, "grok_bridge_last_error")) {
        dlclose(grok_bridge_handle);
        grok_bridge_handle = NULL;
        return 1;
    }
    return 0;
}

static const char *grok_bridge_load_error(void) { return grok_bridge_error; }
static int grok_bridge_call_start(const uint8_t *config, size_t config_len, void **session, char **out) { return grok_bridge_login_start(config, config_len, session, out); }
static int grok_bridge_call_wait(void *session, char **out) { return grok_bridge_login_wait(session, out); }
static int grok_bridge_call_cancel(void *session) { return grok_bridge_login_cancel(session); }
static void grok_bridge_call_session_free(void *session) { grok_bridge_session_free(session); }
static int grok_bridge_call_token_refresh(const uint8_t *auth, size_t auth_len, char **out) { return grok_bridge_token_refresh(auth, auth_len, out); }
static const char *grok_bridge_call_last_error(void) { return grok_bridge_last_error(); }
static void grok_bridge_call_string_free(char *value) { grok_bridge_string_free(value); }
*/
import "C"

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"
)

type grokNativeBridge struct {
	path string
	once sync.Once
	err  error
}

func newGrokNativeBridge(path string) *grokNativeBridge { return &grokNativeBridge{path: path} }

func (b *grokNativeBridge) load() error {
	b.once.Do(func() {
		path := C.CString(b.path)
		defer C.free(unsafe.Pointer(path))
		if code := C.grok_bridge_load(path); code != 0 {
			b.err = errors.New(C.GoString(C.grok_bridge_load_error()))
		}
	})
	return b.err
}

func grokBridgeError(code C.int) error {
	if code == 0 {
		return nil
	}
	message := C.GoString(C.grok_bridge_call_last_error())
	if message == "" {
		message = fmt.Sprintf("Grok Bridge call failed with code %d", int(code))
	}
	return errors.New(message)
}

func (b *grokNativeBridge) loginStart(config []byte) (unsafe.Pointer, string, error) {
	if err := b.load(); err != nil {
		return nil, "", err
	}
	var session unsafe.Pointer
	var output *C.char
	var configPtr *C.uint8_t
	if len(config) > 0 {
		configPtr = (*C.uint8_t)(unsafe.Pointer(&config[0]))
	}
	code := C.grok_bridge_call_start(configPtr, C.size_t(len(config)), &session, &output)
	if err := grokBridgeError(code); err != nil {
		return nil, "", err
	}
	return session, takeGrokBridgeString(output), nil
}

func (b *grokNativeBridge) loginWait(session unsafe.Pointer) (string, error) {
	var output *C.char
	code := C.grok_bridge_call_wait(session, &output)
	if err := grokBridgeError(code); err != nil {
		return "", err
	}
	return takeGrokBridgeString(output), nil
}

func (b *grokNativeBridge) loginCancel(session unsafe.Pointer) error {
	return grokBridgeError(C.grok_bridge_call_cancel(session))
}
func (b *grokNativeBridge) sessionFree(session unsafe.Pointer) {
	if session != nil {
		C.grok_bridge_call_session_free(session)
	}
}
func (b *grokNativeBridge) tokenRefresh(auth []byte) (string, error) {
	if err := b.load(); err != nil {
		return "", err
	}
	var output *C.char
	var authPtr *C.uint8_t
	if len(auth) > 0 {
		authPtr = (*C.uint8_t)(unsafe.Pointer(&auth[0]))
	}
	code := C.grok_bridge_call_token_refresh(authPtr, C.size_t(len(auth)), &output)
	if err := grokBridgeError(code); err != nil {
		return "", err
	}
	return takeGrokBridgeString(output), nil
}

func takeGrokBridgeString(value *C.char) string {
	if value == nil {
		return ""
	}
	result := C.GoString(value)
	C.grok_bridge_call_string_free(value)
	return result
}
