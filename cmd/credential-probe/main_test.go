// SPDX-License-Identifier: GPL-3.0-or-later

package main

import "testing"

func TestRefusesWrites(t *testing.T) {
	if run([]string{"probe"}) == nil {
		t.Fatal("native writes allowed")
	}
}
func TestMemoryProbe(t *testing.T) {
	if e := run([]string{"probe", "--memory", "--reads", "3", "--concurrency", "2"}); e != nil {
		t.Fatal(e)
	}
}

// These combinations must fail before accessing any native store.
func TestIsolatedOptionConflicts(t *testing.T) {
	for _, args := range [][]string{
		{"doctor", "--isolated-keychain"},
		{"probe", "--isolated-keychain", "--memory"},
		{"probe", "--isolated-keychain", "--allow-real-store-writes"},
	} {
		if run(args) == nil {
			t.Fatal("unsafe flag combination accepted")
		}
	}
}
