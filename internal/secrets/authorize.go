// SPDX-License-Identifier: GPL-3.0-or-later

package secrets

import (
	"context"
	"errors"
	"os"

	"golang.org/x/term"
)

var ErrAuthorizationUnsupported = errors.New("foreground authorization is unsupported; unlock the system credential store using its desktop tools, then retry")

// SetupReader permits a single foreground retry against the selected native store.
func SetupReader(store Store) func(context.Context, Ref) ([]byte, error) {
	reader, ok := store.(interface {
		ReadWithUI(context.Context, Ref) ([]byte, error)
	})
	if !ok || !setupForeground() {
		return nil
	}
	return reader.ReadWithUI
}

// CheckAuthorizationDesktop requires local, interactive console ownership. Stdout
// need not be a terminal: callers may redirect a secret-free status report.
func CheckAuthorizationDesktop() error {
	return checkAuthorizationDesktop(os.Getenv("SSH_CONNECTION") != "", term.IsTerminal(int(os.Stdin.Fd())), consoleUser)
}

func checkAuthorizationDesktop(ssh, tty bool, console func() bool) error {
	if ssh || !tty || !console() {
		return errors.New("credential authorization requires a local desktop terminal owned by the console user; unlock the system keychain there, then retry")
	}
	return nil
}

// Authorize explicitly permits macOS Security UI to read an existing reference
// using the same backend as Open. It discards the value and never creates or
// rotates credentials. Callers must first enforce CheckAuthorizationDesktop.
// Native Security calls are synchronous and cannot be canceled once started;
// context cancellation prevents a query that has not yet started. Linux and
// unsupported builds return remediation instead of claiming GUI unlock or
// falling back to memory.
func Authorize(ctx context.Context, ref Ref) error {
	if err := check(ctx, ref); err != nil {
		return err
	}
	return authorizeNative(ctx, ref)
}
