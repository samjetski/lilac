// SPDX-License-Identifier: GPL-3.0-or-later

//go:build integration

package integration

import (
	"context"
	encodingbinary "encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/samjetski/lilac/internal/registry"
)

func TestCredentialReadOnlyFailures(t *testing.T) {
	for _, kind := range []string{"missing", "corrupt", "future", "unversioned", "missing-binding"} {
		t.Run(kind, func(t *testing.T) {
			s := newSandbox(t)
			path := filepath.Join(s.config, registry.Filename)
			want := "credential registry unavailable"
			if kind == "corrupt" {
				if err := os.WriteFile(path, []byte("corrupt database"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if kind != "missing" {
				if err := registry.Initialise(context.Background(), path); err != nil {
					t.Fatal(err)
				}
				want = "credential binding not found"
				if kind != "missing-binding" {
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					var version uint32 = 99
					if kind == "unversioned" {
						version = 0
					}
					encodingbinary.BigEndian.PutUint32(data[60:64], version)
					if err := os.WriteFile(path, data, 0600); err != nil {
						t.Fatal(err)
					}
					want = "unsupported credential registry schema version"
				}
			}
			writeConfig(t, s.config, "[invalid yaml")
			failure(t, s.run(t, nil, "credential", "get", "--binding", "missing", "--non-interactive"), want)
		})
	}
	s := newSandbox(t)
	failure(t, s.run(t, nil, "--dir", filepath.Join(s.root, "absent"), "credential", "get", "--binding", "missing", "--non-interactive"), "credential registry unavailable")
}
