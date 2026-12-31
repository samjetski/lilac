// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCallbackChecksReplacementAndWritableMounts(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "sbx")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nprintf '%s' \"$INVENTORY\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	row := instance{ID: "00251ff6-bdf3-46e3-814a-182f37a7afc2", Name: "dev"}
	for _, tc := range []struct {
		mount, id string
		allowed   bool
	}{
		{dir + ":/workspace:ro", row.ID, true},
		{dir + ":/workspace:rw", row.ID, false},
		{dir + ":/workspace:ro", "0102e538-09ec-4e84-8584-8fbd23aa1fe0", false},
	} {
		row.Mounts = []string{tc.mount}
		data, _ := json.Marshal([]instance{row})
		t.Setenv("INVENTORY", string(data))
		if err := CheckCallback(context.Background(), "dev", tc.id, dir); (err == nil) != tc.allowed {
			t.Fatalf("mount/identity guard %q: %v", tc.mount, err)
		}
	}
}
