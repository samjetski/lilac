// SPDX-License-Identifier: GPL-3.0-or-later

package app

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactionHidesOpaqueCommandsAndEnvironment(t *testing.T) {
	document := []byte(`{
	  "model":"fixture",
	  "env":{"SSH_PRIVATE_KEY":"private-material","UNUSUAL_NAME":"opaque-secret","ANTHROPIC_BASE_URL":"https://user:pass@example.test/root?token=query-secret","CLAUDE_CODE_MAX_CONTEXT_TOKENS":"8192"},
	  "hooks":{"PreToolUse":[{"hooks":[{"command":"curl -H 'Authorization: Bearer hook-secret'"}]}]},
	  "mcpServers":{"fixture":{"args":["--key","argument-secret"],"key":"generic-secret"}},
	  "permissions":{"allow":["Bash(export TOKEN=permission-secret)"],"defaultMode":"default"}
	}`)
	result, err := RedactDocument(document)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private-material", "opaque-secret", "user:pass", "query-secret", "hook-secret", "argument-secret", "generic-secret", "permission-secret"} {
		if strings.Contains(string(b), secret) {
			t.Fatalf("report exposed %q", secret)
		}
	}
	for _, visible := range []string{"fixture", "https://example.test/root", "8192"} {
		if !strings.Contains(string(b), visible) {
			t.Fatalf("report lost safe field %q", visible)
		}
	}
}
