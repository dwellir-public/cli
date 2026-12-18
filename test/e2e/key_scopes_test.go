//go:build e2e

package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const personalKey = `{"id":42,"scope":"personal","user_id":"12345678-0000-0000-0000-000000000001","owner_name":"Ada","owner_email":"ada@example.org","name":"dev","api_key":"9f1c…6789","enabled":true}`

func TestPersonalSecretDelivery(t *testing.T) {
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v4/organization/apikeys":
			_, _ = io.WriteString(w, "["+personalKey+"]")
		case "POST /v4/organization/apikeys":
			writes.Add(1)
			var input struct{ Scope, Name string }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Scope != "personal" || input.Name != "dev" {
				t.Errorf("wrong create request: %+v, %v", input, err)
			}
			_, _ = io.WriteString(w, strings.Replace(personalKey, "9f1c…6789", e2eKey, 1))
		case "POST /v4/organization/apikeys/42/rotate":
			writes.Add(1)
			_, _ = io.WriteString(w, strings.Replace(personalKey, "9f1c…6789", e2eRotatedKey, 1))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	env := map[string]string{"DWELLIR_TOKEN": "test-token", "DWELLIR_API_URL": server.URL}
	run := func(success bool, args ...string) cliResult {
		t.Helper()
		res := runCLIWithConfigDirAndEnvAndDir(t, t.TempDir(), env, dir, append([]string{"keys"}, args...)...)
		out := res.stdout + res.stderr
		if (res.exitCode == 0) != success || strings.Contains(out, e2eKey) || strings.Contains(out, e2eRotatedKey) {
			t.Fatalf("%v: exit %d, output %s", args, res.exitCode, out)
		}
		return res
	}
	run(false, "create", "--name", "dev", "--scope", "other", "--env-file", ".env")
	run(false, "create", "--name", "dev", "--scope", "personal", "--json")
	run(false, "rotate", "42", "--yes", "--json")
	run(false, "env", "dev", "--json")
	run(false, "copy", "42", "--json")
	if _, err := os.Stat(filepath.Join(dir, ".env")); !os.IsNotExist(err) || writes.Load() != 0 {
		t.Fatal("invalid command wrote a key or environment file")
	}
	for _, format := range []string{"--json", "--human", "--toon"} {
		res := run(true, "list", format)
		for _, want := range []string{"42", "personal", "9f1c…6789", "ada@example.org"} {
			if !strings.Contains(res.stdout, want) {
				t.Fatalf("%s list missing %q: %s", format, want, res.stdout)
			}
		}
	}
	checkFile := func(want string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, ".env"))
		if err != nil || string(data) != "DWELLIR_API_KEY='"+want+"'\n" {
			t.Fatalf("wrong saved key: %v", err)
		}
	}
	run(true, "create", "--name", "dev", "--scope", "personal", "--env-file", ".env", "--json")
	checkFile(e2eKey)
	run(false, "rotate", "42", "--yes", "--env-file", ".env")
	if writes.Load() != 1 {
		t.Fatal("rotation started before checking for an existing value")
	}
	run(true, "rotate", "9f1c****6789", "--yes", "--env-file", ".env", "--replace", "--human")
	checkFile(e2eRotatedKey)
}

func TestPersonalKeyReferences(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v4/organization/apikeys":
			_, _ = io.WriteString(w, "["+personalKey+"]")
		case "POST /v4/organization/apikeys/42":
			http.Error(w, `{"detail":"Only organization admins can modify another member's personal API key"}`, http.StatusForbidden)
		case "DELETE /v4/organization/apikeys/42", "GET /v3/user/subscription":
			_, _ = io.WriteString(w, "{}")
		case "GET /v4/organization/ip-whitelists":
			_, _ = io.WriteString(w, `[{"id":7,"name":"office"}]`)
		case "POST /v4/organization/ip-whitelists/7/api-keys/42", "DELETE /v4/organization/ip-whitelists/7/api-keys/42":
			_, _ = io.WriteString(w, `{"id":7,"name":"office"}`)
		case "POST /v4/organization/logs/errors", "POST /v4/organization/analytics":
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"api_keys":["42"]`) {
				t.Errorf("wrong filter %s", body)
			}
			if strings.HasSuffix(r.URL.Path, "errors") {
				_, _ = io.WriteString(w, `{"items":[{"api_key_id":42,"api_key":"9f1c…6789"}]}`)
			} else {
				_, _ = io.WriteString(w, `[{"api_key_id":42,"api_key":"9f1c…6789","requests":1}]`)
			}
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	env := map[string]string{"DWELLIR_TOKEN": "test-token", "DWELLIR_API_URL": server.URL}
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"keys", "disable", "42"}, 2, `"code":"forbidden"`},
		{[]string{"keys", "delete", "dev", "--yes"}, 0, `"status":"deleted"`},
		{[]string{"whitelists", "assign", "office", "9f1c…6789"}, 0, "office"},
		{[]string{"whitelists", "unassign", "office", "dev"}, 0, "office"},
		{[]string{"logs", "errors", "--key", "42"}, 0, `"api_key_name":"dev"`},
		{[]string{"usage", "history", "--api-key", "dev"}, 0, `"api_key_id":42`},
	} {
		res := runCLIWithEnv(t, env, append(tc.args, "--json")...)
		if res.exitCode != tc.code || !strings.Contains(res.stdout, tc.want) {
			t.Errorf("%v: exit %d, %s", tc.args, res.exitCode, res.stdout)
		}
	}
}
