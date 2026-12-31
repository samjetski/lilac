// SPDX-License-Identifier: GPL-3.0-or-later

package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/samjetski/lilac/internal/targetio"
)

type installingTarget struct {
	*fakeTarget
	present, fail bool
	installs      int
}

func (t *installingTarget) EnsureClient(_ context.Context, name string, dry bool) (targetio.Installation, error) {
	r := targetio.Installation{Path: "/home/test/.local/bin/claude", Status: "planned"}
	if name == "opencode" {
		r.Path = "/home/test/.opencode/bin/opencode"
	}
	if t.present {
		r.Status = "present"
	} else if !dry {
		t.installs++
		if t.fail {
			return r, errors.New("secret-installer-output")
		}
		t.present = true
		r.Status = "installed"
		// The native installer can touch settings; setup must re-plan afterward.
		if name == "opencode" {
			t.files["/home/test/.config/opencode/opencode.jsonc"] = []byte(`{"snapshots":false}`)
		} else {
			t.files["/home/test/.claude/settings.json"] = []byte(`{"theme":"dark"}`)
		}
	}
	return r, nil
}

func TestInstallOpenCodeRefreshesSelectedAdapter(t *testing.T) {
	s, g, target, o := fixture(t)
	tr := &installingTarget{fakeTarget: target}
	o.Client, o.Install = "opencode", true
	r, err := s.Setup(context.Background(), tr, o)
	if err != nil || r.Installation.Status != "installed" || g.minted != 1 {
		t.Fatalf("install failed: %v", err)
	}
	doc := string(tr.files["/home/test/.config/opencode/opencode.jsonc"])
	if !strings.Contains(doc, `"snapshots"`) || !strings.Contains(doc, `"providers"`) {
		t.Fatal("lost installer edits or planned wrong adapter")
	}
}

func TestInstallPreviewApplyAndRepeat(t *testing.T) {
	s, g, target, o := fixture(t)
	tr := &installingTarget{fakeTarget: target}
	o.Install, o.DryRun = true, true
	r, err := s.Setup(context.Background(), tr, o)
	if err != nil || r.Installation.Status != "planned" || tr.installs != 0 || g.minted != 0 {
		t.Fatalf("preview: %+v %v", r, err)
	}
	if _, err := os.Stat(s.Dir); !os.IsNotExist(err) {
		t.Fatal("preview wrote state")
	}
	o.DryRun = false
	r, err = s.Setup(context.Background(), tr, o)
	if err != nil || r.Installation.Status != "installed" || tr.installs != 1 || g.minted != 1 {
		t.Fatalf("install: %+v %v", r, err)
	}
	if !strings.Contains(string(tr.files["/home/test/.claude/settings.json"]), `"theme": "dark"`) &&
		!strings.Contains(string(tr.files["/home/test/.claude/settings.json"]), `"theme":"dark"`) {
		t.Fatal("lost installer changes")
	}
	writes := tr.writes
	r, err = s.Setup(context.Background(), tr, o)
	if err != nil || r.Installation.Status != "present" || tr.installs != 1 || g.minted != 1 || tr.writes != writes {
		t.Fatalf("repeat: %+v %v", r, err)
	}
}

func TestInstallFailureBeforeMintAndWrite(t *testing.T) {
	s, g, target, o := fixture(t)
	tr := &installingTarget{fakeTarget: target, fail: true}
	o.Install = true
	r, err := s.Setup(context.Background(), tr, o)
	if !errors.Is(err, ErrInstall) || r.ClientStatus != "failed" || g.minted != 0 || tr.writes != 0 {
		t.Fatalf("failure: %+v %v", r, err)
	}
	tr.fail = false
	if _, err := s.Setup(context.Background(), tr, o); err != nil {
		t.Fatal("retry:", err)
	}
}

func TestInstallOptInAndIdentityGuard(t *testing.T) {
	s, _, target, o := fixture(t)
	tr := &installingTarget{fakeTarget: target}
	if r, err := s.Setup(context.Background(), tr, o); err != nil || r.Installation != nil || tr.installs != 0 {
		t.Fatal("installation without opt-in", err)
	}
	tr.identity = "different-machine"
	o.Install = true
	if _, err := s.Setup(context.Background(), tr, o); !errors.Is(err, ErrTargetChanged) || tr.installs != 0 {
		t.Fatal("installation before identity guard", err)
	}
}
