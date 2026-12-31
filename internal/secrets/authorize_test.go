// SPDX-License-Identifier: GPL-3.0-or-later

package secrets

import "testing"

func TestAuthorizationDesktopGuard(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		ssh, tty, console, ok bool
	}{
		{"ssh", true, true, true, false},
		{"pipe", false, false, true, false},
		{"other console user", false, true, false, false},
		{"desktop", false, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			err := checkAuthorizationDesktop(tc.ssh, tc.tty, func() bool { called = true; return tc.console })
			if (err == nil) != tc.ok {
				t.Fatalf("guard: %v", err)
			}
			if (tc.ssh || !tc.tty) && called {
				t.Fatal("consulted console after rejecting session")
			}
		})
	}
}
