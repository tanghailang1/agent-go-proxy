//go:build !cgo || windows

package main

import (
	"errors"
	"unsafe"
)

type grokNativeBridge struct{ path string }

func newGrokNativeBridge(path string) *grokNativeBridge { return &grokNativeBridge{path: path} }
func (b *grokNativeBridge) load() error {
	return errors.New("Grok Bridge requires cgo and dlopen support")
}
func (b *grokNativeBridge) loginStart(config []byte) (unsafe.Pointer, string, error) {
	return nil, "", b.load()
}
func (b *grokNativeBridge) loginWait(session unsafe.Pointer) (string, error) { return "", b.load() }
func (b *grokNativeBridge) loginCancel(session unsafe.Pointer) error         { return b.load() }
func (b *grokNativeBridge) sessionFree(session unsafe.Pointer)               {}
func (b *grokNativeBridge) tokenRefresh(auth []byte) (string, error)         { return "", b.load() }
