// SPDX-License-Identifier: GPL-3.0-or-later

package client

// UserError is a fixed, credential-free diagnostic produced by a client adapter.
// Transport and parser errors must not be wrapped without first removing payloads.
type UserError struct{ Message string }

func (e *UserError) Error() string { return e.Message }
