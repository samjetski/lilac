// SPDX-License-Identifier: GPL-3.0-or-later

// Package targetio embeds the bounded Python target executor and its wire types.
package targetio

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os/exec"
	"time"
)

// Helper is a standalone Python 3.10+ standard-library program. Send one Request
// on stdin; stdout contains one Report. Payloads must not be logged.
//
//go:embed helper.py
var Helper string

//go:embed message.py
var MessageHelper string

// Request is protocol version 1. Root must be absolute and symlink-free; Path
// must be root-relative. ExpectedSHA256 is lowercase hex or "missing".
type Request struct {
	Version        int             `json:"version"`
	Root           string          `json:"root"`
	Path           string          `json:"path"`
	Op             string          `json:"op"`
	Format         string          `json:"format"`
	ExpectedSHA256 string          `json:"expected_sha256,omitempty"`
	Mode           uint32          `json:"mode,omitempty"`
	Patch          json.RawMessage `json:"patch,omitempty"`
	Keys           []string        `json:"keys,omitempty"`
	ContentBase64  string          `json:"content_base64,omitempty"`
	CreateParents  bool            `json:"create_parents,omitempty"`
}

type Report struct {
	Version      int    `json:"version"`
	Status       string `json:"status"`
	Path         string `json:"path,omitempty"`
	Code         string `json:"code,omitempty"`
	BeforeSHA256 string `json:"before_sha256,omitempty"`
	AfterSHA256  string `json:"after_sha256,omitempty"`
	Durability   string `json:"durability,omitempty"`
}

// Run executes the embedded helper locally with an explicit Python executable.
// Target errors return both a structured report and an error. Stderr and input
// are deliberately excluded from errors because they may contain secret values.
func Run(ctx context.Context, python string, request Request) (Report, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	data, err := json.Marshal(request)
	if err != nil {
		return Report{}, fmt.Errorf("encode target request")
	}
	cmd := exec.CommandContext(ctx, python, "-I", "-c", Helper)
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = bytes.NewReader(data)
	out, runErr := cmd.Output()
	var report Report
	if err := json.Unmarshal(out, &report); err != nil || report.Version != 1 {
		return Report{}, fmt.Errorf("target helper unavailable or invalid report")
	}
	if report.Status == "error" {
		return report, fmt.Errorf("target helper: %s", report.Code)
	}
	if runErr != nil || (report.Status != "noop" && report.Status != "applied") {
		return report, fmt.Errorf("target helper execution failed")
	}
	return report, nil
}
