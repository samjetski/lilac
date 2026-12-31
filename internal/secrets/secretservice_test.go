// SPDX-License-Identifier: GPL-3.0-or-later

package secrets

import (
	"context"
	"errors"
	"github.com/godbus/dbus/v5"
	"strings"
	"testing"
)

func TestSecretServiceProtocol(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		op                     int
		locked, exists, prompt bool
		want                   error
	}{
		{"missing", 0, false, false, false, ErrNotFound},
		{"locked get", 0, true, true, false, ErrLocked},
		{"locked put", 1, true, true, false, ErrLocked},
		{"locked delete", 2, true, true, false, ErrLocked},
		{"get", 0, false, true, false, nil},
		{"replace", 1, false, true, false, nil},
		{"create", 1, false, false, false, nil},
		{"create prompt", 1, false, false, true, ErrLocked},
		{"delete prompt", 2, false, true, true, ErrLocked},
		{"delete", 2, false, true, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := false
			session := dbus.ObjectPath("/session/test")
			item := dbus.ObjectPath("/item/test")
			call := func(path dbus.ObjectPath, method string, args ...any) *dbus.Call {
				reply := &dbus.Call{}
				switch method {
				case serviceInterface + ".OpenSession":
					if args[0] != "plain" {
						t.Fatal("wrong session algorithm")
					}
					reply.Body = []any{dbus.MakeVariant(""), session}
				case "org.freedesktop.Secret.Session.Close":
					closed = true
				case serviceInterface + ".SearchItems":
					attrs := args[0].(map[string]string)
					if attrs["application"] != "lilac" || attrs["service"] != "s" || attrs["account"] != "a" {
						t.Fatal("wrong attributes")
					}
					unlocked, locked := []dbus.ObjectPath{}, []dbus.ObjectPath{}
					if tc.locked {
						locked = append(locked, item)
					} else if tc.exists {
						unlocked = append(unlocked, item)
					}
					reply.Body = []any{unlocked, locked}
				case itemInterface + ".GetSecret":
					reply.Body = []any{wireSecret{session, []byte{}, []byte("generated"), "application/octet-stream"}}
				case itemInterface + ".SetSecret":
					if string(args[0].(wireSecret).Value) != "generated" {
						t.Fatal("wrong replacement")
					}
				case serviceInterface + ".ReadAlias":
					reply.Body = []any{dbus.ObjectPath("/collection/test")}
				case "org.freedesktop.DBus.Properties.Get":
					reply.Body = []any{dbus.MakeVariant(false)}
				case collectionInterface + ".CreateItem":
					if args[2] != true {
						t.Fatal("replace must be true")
					}
					p := dbus.ObjectPath("/")
					if tc.prompt {
						p = "/prompt/test"
					}
					reply.Body = []any{item, p}
				case itemInterface + ".Delete":
					p := dbus.ObjectPath("/")
					if tc.prompt {
						p = "/prompt/test"
					}
					reply.Body = []any{p}
				default:
					t.Fatalf("forbidden/unexpected method: %s", method)
				}
				return reply
			}
			value, e := serviceOperation(context.Background(), Ref{"s", "a"}, tc.op, []byte("generated"), call)
			if !errors.Is(e, tc.want) {
				t.Fatalf("got %v want %v", e, tc.want)
			}
			if !closed {
				t.Fatal("session not closed")
			}
			if tc.op == 0 && e == nil && string(value) != "generated" {
				t.Fatal("get mismatch")
			}
		})
	}
}
func TestBusErrorsAndTransport(t *testing.T) {
	for _, address := range []string{"", "tcp:host=localhost", "autolaunch:", "unix:path=/tmp/bus;tcp:host=localhost"} {
		if localAddress(address) {
			t.Fatal("nonlocal accepted")
		}
	}
	if !localAddress("unix:path=/tmp/bus") {
		t.Fatal("unix rejected")
	}
	for _, name := range []string{"org.freedesktop.Secret.Error.IsLocked", "org.freedesktop.DBus.Error.AccessDenied", "org.freedesktop.DBus.Error.Disconnected"} {
		e := busError(context.Background(), dbus.Error{Name: name, Body: []any{"never-print-this"}})
		if e == nil || strings.Contains(e.Error(), "never-print-this") {
			t.Fatal("unsafe error")
		}
	}
}
