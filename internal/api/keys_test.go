package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestListKeys(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("expected GET, got %s", r.Method)
		}
		if r.URL.Path != "/v4/organization/apikeys" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`[{"api_key":"` + testKey + `","name":"test-key","enabled":true}]`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "token")
	ka := NewKeysAPI(client)
	result, err := ka.List()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("expected 1 key, got %d", len(result))
	}
	if result[0].Name != "test-key" || result[0].APIKey.Reveal() != testKey {
		t.Errorf("expected test-key with the full key, got %s %q", result[0].Name, result[0].APIKey.Reveal())
	}
}

func TestCreateKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/v4/organization/apikeys" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		var input CreateKeyInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Errorf("failed to decode request: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"api_key":"` + testKey + `","name":"` + input.Name + `","enabled":true}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "token")
	ka := NewKeysAPI(client)
	result, err := ka.Create(CreateKeyInput{Name: "my-key"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Name != "my-key" || result.APIKey.Reveal() != testKey {
		t.Errorf("expected my-key with the full key, got %s %q", result.Name, result.APIKey.Reveal())
	}
}

func TestUpdateSendsFullPayload(t *testing.T) {
	current := APIKey{
		APIKey:       NewSecret("abc-123"),
		Name:         "old-name",
		Enabled:      true,
		DailyQuota:   nil,
		MonthlyQuota: nil,
	}

	var updateBody string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v4/organization/apikeys/abc-123":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("failed to read body: %v", err)
			}
			updateBody = string(body)
			_, _ = w.Write([]byte(`{"api_key":"abc-123","name":"new-name","enabled":true}`))
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL, "token")
	ka := NewKeysAPI(client)
	name := "new-name"
	_, err := ka.Update(current, UpdateKeyInput{Name: &name})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(updateBody, `"name":"new-name"`) {
		t.Fatalf("expected request to include name, got %s", updateBody)
	}
	if !strings.Contains(updateBody, `"enabled":true`) {
		t.Fatalf("expected request to include enabled field, got %s", updateBody)
	}
	if !strings.Contains(updateBody, `"daily_quota":null`) {
		t.Fatalf("expected request to include daily_quota field, got %s", updateBody)
	}
	if !strings.Contains(updateBody, `"monthly_quota":null`) {
		t.Fatalf("expected request to include monthly_quota field, got %s", updateBody)
	}
}

func TestFindKey(t *testing.T) {
	keys := []APIKey{
		{APIKey: NewSecret("9f1c2d3e-4b5a-6789-abcd-ef0123456789"), Name: "CI"},
		{APIKey: NewSecret("1234abcd-0000-1111-2222-333344445555"), Name: "dup"},
		{APIKey: NewSecret("5678abcd-0000-1111-2222-333344446666"), Name: "dup"},
	}
	for _, selector := range []string{"ci", "9f1c****6789", "9f1c2d3e-4b5a-6789-abcd-ef0123456789"} {
		key, err := FindKey(keys, selector)
		if err != nil || key.Name != "CI" {
			t.Errorf("FindKey(%q) = %q, %v; want CI", selector, key.Name, err)
		}
	}

	var lookupErr *KeyLookupError
	if _, err := FindKey(keys, "missing"); !errors.As(err, &lookupErr) || lookupErr.Ambiguous {
		t.Errorf("expected not-found lookup error, got %v", err)
	}
	_, err := FindKey(keys, "dup")
	if !errors.As(err, &lookupErr) || !lookupErr.Ambiguous {
		t.Fatalf("expected ambiguous lookup error, got %v", err)
	}
	if got := strings.Join(lookupErr.Candidates, ", "); got != "dup (1234****5555), dup (5678****6666)" {
		t.Errorf("unexpected candidates %q", got)
	}
	if strings.Contains(err.Error(), "abcd-0000") {
		t.Errorf("lookup error leaks a key: %v", err)
	}
}

func TestUpdateRetriesTimeoutOnce(t *testing.T) {
	client := NewClient("https://example.com", "token")

	var postCount int32
	client.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch {
			case req.Method == http.MethodPost && req.URL.Path == "/v4/organization/apikeys/abc-123":
				count := atomic.AddInt32(&postCount, 1)
				if count == 1 {
					return nil, timeoutErr{err: context.DeadlineExceeded}
				}
				return jsonResponse(req, http.StatusOK, []byte(`{"api_key":"abc-123","name":"renamed","enabled":true}`)), nil
			default:
				t.Fatalf("unexpected request: %s %s", req.Method, req.URL.Path)
				return nil, context.Canceled
			}
		}),
	}

	ka := NewKeysAPI(client)
	name := "renamed"
	key, err := ka.Update(APIKey{APIKey: NewSecret("abc-123"), Name: "key", Enabled: true}, UpdateKeyInput{Name: &name})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if key.Name != "renamed" {
		t.Fatalf("expected renamed key, got %q", key.Name)
	}
	if got := atomic.LoadInt32(&postCount); got != 2 {
		t.Fatalf("expected 2 POST attempts, got %d", got)
	}
}

func TestDeleteKey(t *testing.T) {
	var gotMethod string
	var gotPath string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewClient(server.URL, "token")
	ka := NewKeysAPI(client)

	result, err := ka.Delete(NewSecret("abc-123"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.CleanupPending {
		t.Fatal("expected cleanup pending to be false")
	}

	if gotMethod != http.MethodDelete {
		t.Fatalf("expected DELETE, got %s", gotMethod)
	}
	if gotPath != "/v4/organization/apikeys/abc-123" {
		t.Fatalf("unexpected path: %s", gotPath)
	}
}

func TestDeleteKeyReturnsCleanupPendingDetails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("expected DELETE, got %s", r.Method)
		}
		if r.URL.Path != "/v4/organization/apikeys/abc-123" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusAccepted)
		if err := json.NewEncoder(w).Encode(deleteKeyResponse{
			CleanupPending:       true,
			UnreachableEndpoints: []string{"http://dead-haproxy:5555"},
		}); err != nil {
			t.Errorf("failed to write response: %v", err)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL, "token")
	ka := NewKeysAPI(client)

	result, err := ka.Delete(NewSecret("abc-123"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.CleanupPending {
		t.Fatal("expected cleanup pending to be true")
	}
}

func TestDeleteKeyTreatsEmptyAcceptedResponseAsCleanupPending(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("expected DELETE, got %s", r.Method)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	client := NewClient(server.URL, "token")
	ka := NewKeysAPI(client)

	result, err := ka.Delete(NewSecret("abc-123"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.CleanupPending {
		t.Fatal("expected cleanup pending to be true")
	}
}

func TestDeleteKeyReturnsAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"detail":"API key not found"}`, http.StatusNotFound)
	}))
	defer server.Close()

	result, err := NewKeysAPI(NewClient(server.URL, "token")).Delete(NewSecret("missing"))
	if err == nil || result != nil {
		t.Fatalf("expected an error and no result, got %#v, %v", result, err)
	}
}

func TestRotateKey(t *testing.T) {
	const newKey = "1a2b3c4d-0000-1111-2222-333344445555"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/v4/organization/apikeys/abc-123/rotate" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if body, _ := io.ReadAll(r.Body); len(body) != 0 {
			t.Errorf("expected no request body, got %q", body)
		}
		_, _ = w.Write([]byte(`{"api_key":"` + newKey + `","name":"ci","enabled":true,"daily_quota":100}`))
	}))
	defer server.Close()

	key, err := NewKeysAPI(NewClient(server.URL, "token")).Rotate(NewSecret("abc-123"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if key.APIKey.Reveal() != newKey || key.Name != "ci" || !key.Enabled || key.DailyQuota == nil || *key.DailyQuota != 100 {
		t.Errorf("unexpected rotated key: %+v", key)
	}
}

func TestRotateKeyDoesNotRetryTimeout(t *testing.T) {
	client := NewClient("https://example.com", "token")
	var postCount int32
	client.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			atomic.AddInt32(&postCount, 1)
			return nil, timeoutErr{err: context.DeadlineExceeded}
		}),
	}

	key, err := NewKeysAPI(client).Rotate(NewSecret("abc-123"))
	if err == nil || key != nil {
		t.Fatalf("expected an error and no key, got %#v, %v", key, err)
	}
	if got := atomic.LoadInt32(&postCount); got != 1 {
		t.Fatalf("expected 1 POST attempt, got %d", got)
	}
}

func TestRotateKeyReturnsAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"detail":"API key not found"}`, http.StatusNotFound)
	}))
	defer server.Close()

	key, err := NewKeysAPI(NewClient(server.URL, "token")).Rotate(NewSecret("missing"))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound || key != nil {
		t.Fatalf("expected a 404 APIError and no key, got %#v, %v", key, err)
	}
}

func TestRotateKeyRejectsSuccessWithoutANewKey(t *testing.T) {
	for name, body := range map[string]string{"empty": "", "null": "null", "object": "{}"} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()

			key, err := NewKeysAPI(NewClient(server.URL, "token")).Rotate(NewSecret("abc-123"))
			if !errors.Is(err, ErrRotateNoKey) || key != nil {
				t.Fatalf("expected ErrRotateNoKey and no key, got %#v, %v", key, err)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func jsonResponse(req *http.Request, status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(string(body))),
		Header:     make(http.Header),
		Request:    req,
	}
}

type timeoutErr struct {
	err error
}

func (e timeoutErr) Error() string {
	return e.err.Error()
}

func (e timeoutErr) Timeout() bool {
	return true
}

func (e timeoutErr) Temporary() bool {
	return true
}

var _ net.Error = timeoutErr{}

func TestFindKeyRejectsAmbiguousPersonalSelectors(t *testing.T) {
	keys := []APIKey{
		{ID: 42, Scope: "personal", Name: "dev", APIKey: NewSecret("abcd…6789")},
		{ID: 43, Scope: "personal", Name: "42", APIKey: NewSecret("abcd…6789")},
	}
	for _, selector := range []string{"42", "abcd…6789", "abcd****6789"} {
		_, err := FindKey(keys, selector)
		var lookup *KeyLookupError
		if !errors.As(err, &lookup) || !lookup.Ambiguous || !strings.Contains(lookup.Candidates[1], "ID 43") {
			t.Errorf("expected both candidates for %q, got %v", selector, err)
		}
	}
	key, err := FindKey(keys, "43")
	if err != nil || key.Reference().Reveal() != "43" {
		t.Errorf("expected ID 43, got %v, %v", key, err)
	}
}
