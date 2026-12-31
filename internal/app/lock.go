// SPDX-License-Identifier: GPL-3.0-or-later

package app

import "errors"

var ErrSetupBusy = errors.New("another setup owns this state root; wait for it to finish before retrying or resuming")
var ErrSetupLockUnavailable = errors.New("setup state lock unavailable; use an owned local state directory with a private regular lock file")
