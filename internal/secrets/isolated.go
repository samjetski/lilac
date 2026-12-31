// SPDX-License-Identifier: GPL-3.0-or-later

package secrets

// Isolated is a disposable native probe store. Close deletes only its keychain.
// Reopen, Lock, Unlock and Close must not overlap operations on the store.
// This fixture is only for standalone probes, not an application backend.
type Isolated interface {
	Store
	Reopen() error
	Lock() error
	Unlock() error
	Close() error
}
