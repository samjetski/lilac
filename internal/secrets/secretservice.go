// SPDX-License-Identifier: GPL-3.0-or-later

package secrets

import (
	"context"
	"errors"
	"github.com/godbus/dbus/v5"
	"os"
	"strconv"
	"strings"
	"time"
)

const destination = "org.freedesktop.secrets"
const serviceInterface = "org.freedesktop.Secret.Service"
const itemInterface = "org.freedesktop.Secret.Item"
const collectionInterface = "org.freedesktop.Secret.Collection"
const root dbus.ObjectPath = "/org/freedesktop/secrets"

type secretService struct{}
type wireSecret struct {
	Session     dbus.ObjectPath
	Parameters  []byte
	Value       []byte
	ContentType string
}

func busError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var e dbus.Error
	if errors.As(err, &e) {
		switch e.Name {
		case "org.freedesktop.Secret.Error.IsLocked", "org.freedesktop.DBus.Error.AccessDenied":
			return ErrLocked
		}
	}
	return ErrUnavailable
}

func itemError(ctx context.Context, err error) error {
	var e dbus.Error
	if ctx.Err() == nil && errors.As(err, &e) && (e.Name == "org.freedesktop.Secret.Error.NoSuchObject" || e.Name == "org.freedesktop.DBus.Error.UnknownObject") {
		return ErrNotFound
	}
	return busError(ctx, err)
}

// Only explicit local Unix session buses are accepted. EXTERNAL authenticates
// using OS peer credentials; plain Secret Service sessions are not encryption.
func localAddress(a string) bool {
	if a == "" {
		return false
	}
	for _, part := range strings.Split(a, ";") {
		if !strings.HasPrefix(part, "unix:") {
			return false
		}
	}
	return true
}
func (secretService) run(ctx context.Context, r Ref, op int, value []byte) ([]byte, error) {
	if e := check(ctx, r); e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	address := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if !localAddress(address) {
		return nil, ErrUnavailable
	}
	conn, e := dbus.Dial(address, dbus.WithContext(ctx))
	if e != nil {
		return nil, busError(ctx, e)
	}
	defer conn.Close()
	// Close also interrupts authentication when the operation deadline expires.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if e = conn.Auth([]dbus.Auth{dbus.AuthExternal(strconv.Itoa(os.Getuid()))}); e != nil {
		return nil, busError(ctx, e)
	}
	if e = conn.Hello(); e != nil {
		return nil, busError(ctx, e)
	}
	call := func(path dbus.ObjectPath, method string, args ...any) *dbus.Call {
		return conn.Object(destination, path).CallWithContext(ctx, method, 0, args...)
	}
	return serviceOperation(ctx, r, op, value, call)
}

type serviceCall func(dbus.ObjectPath, string, ...any) *dbus.Call

func serviceOperation(ctx context.Context, r Ref, op int, value []byte, call serviceCall) ([]byte, error) {
	var e error
	var output dbus.Variant
	var session dbus.ObjectPath
	if e = call(root, serviceInterface+".OpenSession", "plain", dbus.MakeVariant("")).Store(&output, &session); e != nil {
		return nil, busError(ctx, e)
	}
	if session == "/" || !session.IsValid() {
		return nil, ErrUnavailable
	}
	defer call(session, "org.freedesktop.Secret.Session.Close")
	attrs := map[string]string{"application": "lilac", "service": r.Service, "account": r.Account}
	var unlocked, locked []dbus.ObjectPath
	if e = call(root, serviceInterface+".SearchItems", attrs).Store(&unlocked, &locked); e != nil {
		return nil, busError(ctx, e)
	}
	if len(locked) > 0 {
		return nil, ErrLocked
	}
	if len(unlocked) > 1 {
		return nil, ErrUnavailable
	} // ambiguous references must not overwrite arbitrary items
	if op == 0 {
		if len(unlocked) == 0 {
			return nil, ErrNotFound
		}
		var secret wireSecret
		if e = call(unlocked[0], itemInterface+".GetSecret", session).Store(&secret); e != nil {
			return nil, itemError(ctx, e)
		}
		if secret.Session != session || len(secret.Parameters) != 0 {
			return nil, ErrUnavailable
		}
		return secret.Value, nil
	}
	var prompt dbus.ObjectPath
	if op == 2 {
		if len(unlocked) == 0 {
			return nil, ErrNotFound
		}
		if e = call(unlocked[0], itemInterface+".Delete").Store(&prompt); e != nil {
			return nil, itemError(ctx, e)
		}
	} else {
		secret := wireSecret{session, []byte{}, value, "application/octet-stream"}
		if len(unlocked) == 1 {
			e = call(unlocked[0], itemInterface+".SetSecret", secret).Err
			return nil, itemError(ctx, e)
		}
		var collection dbus.ObjectPath
		if e = call(root, serviceInterface+".ReadAlias", "default").Store(&collection); e != nil {
			return nil, busError(ctx, e)
		}
		if collection == "/" {
			return nil, ErrUnavailable
		}
		var state dbus.Variant
		if e = call(collection, "org.freedesktop.DBus.Properties.Get", collectionInterface, "Locked").Store(&state); e != nil {
			return nil, busError(ctx, e)
		}
		isLocked, ok := state.Value().(bool)
		if !ok {
			return nil, ErrUnavailable
		}
		if isLocked {
			return nil, ErrLocked
		}
		props := map[string]dbus.Variant{itemInterface + ".Label": dbus.MakeVariant("lilac credential"), itemInterface + ".Attributes": dbus.MakeVariant(attrs)}
		var item dbus.ObjectPath
		if e = call(collection, collectionInterface+".CreateItem", props, secret, true).Store(&item, &prompt); e != nil {
			return nil, busError(ctx, e)
		}
	}
	if prompt != "/" {
		return nil, ErrLocked
	} // Never invoke Prompt or Unlock.
	return nil, nil
}
func (s secretService) Get(c context.Context, r Ref) ([]byte, error) { return s.run(c, r, 0, nil) }
func (s secretService) Put(c context.Context, r Ref, v []byte) error {
	_, e := s.run(c, r, 1, v)
	return e
}
func (s secretService) Delete(c context.Context, r Ref) error { _, e := s.run(c, r, 2, nil); return e }
