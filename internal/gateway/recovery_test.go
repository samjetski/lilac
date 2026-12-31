// SPDX-License-Identifier: GPL-3.0-or-later

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestDeleteKeyAliasContract(t *testing.T) {
	const alias = "lilac-binding-exact-recovery"
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/key/delete" || r.URL.RawQuery != "" {
			t.Errorf("unexpected request method/path/query")
		}
		if r.Header.Get("Authorization") != "Bearer admin-secret" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("incorrect authentication or content type")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if !reflect.DeepEqual(body, map[string]any{"key_aliases": []any{alias}}) {
			t.Errorf("unexpected alias deletion body: %v", body)
		}
		fmt.Fprint(w, `{"deleted_keys":["response-secret"]}`)
	}))
	defer s.Close()
	c, _ := NewClient(s.URL, "admin-secret")
	if err := c.DeleteKeyAlias(context.Background(), alias); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "  ", "\u00a0", "alias\nsecret", "alias\tsecret", "alias\x00", "alias\u007f"} {
		if err := c.DeleteKeyAlias(context.Background(), invalid); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("invalid alias accepted or disclosed", err)
		}
	}
	if calls != 1 {
		t.Fatalf("invalid aliases caused requests: %d calls", calls)
	}
}

func TestHTTPErrorStatusAndSanitization(t *testing.T) {
	for _, status := range []int{301, 401, 403, 404, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				fmt.Fprint(w, "admin-secret alias-secret response-secret")
			}))
			defer s.Close()
			c, _ := NewClient(s.URL, "admin-secret")
			err := c.DeleteKeyAlias(context.Background(), "alias-secret")
			var httpErr *HTTPError
			if !errors.As(fmt.Errorf("cleanup: %w", err), &httpErr) || httpErr.Status != status {
				t.Fatalf("expected typed HTTP %d, got %v", status, err)
			}
			if err.Error() != fmt.Sprintf("gateway request failed (HTTP %d)", status) {
				t.Fatal("unexpected or unsanitized HTTP error", err)
			}
		})
	}
	c, _ := NewClient("http://gateway.invalid", "admin-secret")
	c.HTTP = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("network failure containing admin-secret")
	})}
	err := c.DeleteKeyAlias(context.Background(), "alias-secret")
	var httpErr *HTTPError
	if err == nil || errors.As(err, &httpErr) || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "gateway.invalid") {
		t.Fatal("network error misclassified or disclosed", err)
	}
}

func TestAbsentAliasRequiresAuthoritativeEmptySearch(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		gone       bool
	}{
		{"absent", `{"keys":[],"total_count":0}`, true},
		{"existing", `{"keys":[{"key_alias":"owned-alias"}],"total_count":1}`, false},
		{"missing count", `{"keys":[]}`, false},
		{"missing list", `{"total_count":0}`, false},
		{"malformed", `not JSON`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer admin-secret" {
					t.Error("missing admin authentication")
				}
				if r.URL.Path == "/key/delete" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if r.Method != "GET" || r.URL.Path != "/key/list" || r.URL.Query().Get("search") != "owned-alias" || r.URL.Query().Get("return_full_object") != "true" {
					t.Error("incorrect absence check")
				}
				fmt.Fprint(w, tc.body)
			}))
			defer s.Close()
			c, _ := NewClient(s.URL, "admin-secret")
			if err := c.DeleteKeyAlias(context.Background(), "owned-alias"); (err == nil) != tc.gone {
				t.Fatalf("unexpected cleanup result: %v", err)
			}
		})
	}
}
