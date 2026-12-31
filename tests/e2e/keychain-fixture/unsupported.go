// SPDX-License-Identifier: GPL-3.0-or-later

//go:build e2e && (!darwin || !cgo)

package main

func platformAPI() nativeAPI {
	return nativeAPI{
		create: func(config) (fixture, response) { return nil, failure("unsupported_platform") },
		read: func(string, string, string, bool) response {
			r := failure("unsupported_platform")
			n := 0
			r.OSStatus = &n
			return r
		},
	}
}
