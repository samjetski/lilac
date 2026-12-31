// SPDX-License-Identifier: GPL-3.0-or-later

package registry

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTargetPythonRoundTripAndAttemptUpdates(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), Filename)
	if err := Initialise(ctx, file); err != nil {
		t.Fatal(err)
	}
	record := fixtureClient()
	at := time.Now().UTC()
	for _, python := range []string{"", "/opt/homebrew/bin/python3", "python3", "/opt/helper tools/python3", ""} {
		record.TargetPython = python
		begun, err := BeginAttempt(ctx, file, record, at)
		if err != nil || begun.TargetPython != python {
			t.Fatalf("begin: %+v %v", begun, err)
		}
		record.ID = begun.ID
		if err := FinishAttempt(ctx, file, record.ID, at.Add(time.Second), true, true, ""); err != nil {
			t.Fatal(err)
		}
		got, err := GetClient(ctx, file, record.ID)
		if err != nil || got.TargetPython != python {
			t.Fatalf("get: %+v %v", got, err)
		}
		found, err := FindClient(ctx, file, record.Kind, record.Target, record.Client, record.SettingsPath)
		if err != nil || found.TargetPython != python {
			t.Fatalf("find: %+v %v", found, err)
		}
		listed, err := ListClients(ctx, file)
		if err != nil || len(listed) != 1 || listed[0].TargetPython != python {
			t.Fatalf("list: %+v %v", listed, err)
		}
		data, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		if _, present := fields["target_python"]; present != (python != "") {
			t.Fatalf("target_python omission: %s", data)
		}
		at = at.Add(2 * time.Second)
	}
}

func TestTargetPythonMetadataValidation(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), Filename)
	if err := Initialise(ctx, file); err != nil {
		t.Fatal(err)
	}
	for _, python := range []string{"python3\n", "python\x00", "python\t3", "python\u0085", "python\xff", strings.Repeat("p", 4097)} {
		record := fixtureClient()
		record.TargetPython = python
		if _, err := BeginAttempt(ctx, file, record, time.Now()); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid interpreter accepted: %v", err)
		}
	}
	if records, err := ListClients(ctx, file); err != nil || len(records) != 0 {
		t.Fatalf("invalid metadata persisted: %+v %v", records, err)
	}
}
