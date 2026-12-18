package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

const apiKeysBasePath = "/v4/organization/apikeys"

type APIKey struct {
	ID           int64  `json:"id"`
	Scope        string `json:"scope"`
	UserID       string `json:"user_id,omitempty"`
	OwnerName    string `json:"owner_name,omitempty"`
	OwnerEmail   string `json:"owner_email,omitempty"`
	APIKey       Secret `json:"api_key"`
	Name         string `json:"name"`
	Enabled      bool   `json:"enabled"`
	DailyQuota   *int   `json:"daily_quota,omitempty"`
	MonthlyQuota *int   `json:"monthly_quota,omitempty"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

// Reference prefers the ID so requests never need a personal secret.
// Older servers only return the full organization key.
func (k APIKey) Reference() Secret {
	if k.ID > 0 {
		return NewSecret(strconv.FormatInt(k.ID, 10))
	}
	return k.APIKey
}

// Exportable reports whether a listed key can supply credentials.
func (k APIKey) Exportable() bool {
	return k.Scope != "personal" && k.APIKey.Usable()
}

func (k APIKey) Owner() string {
	if k.OwnerName != "" && k.OwnerEmail != "" {
		return k.OwnerName + " <" + k.OwnerEmail + ">"
	}
	return k.OwnerName + k.OwnerEmail
}

func (k APIKey) Details() string {
	details := k.APIKey.Masked()
	if k.ID > 0 {
		details += fmt.Sprintf(", ID %d", k.ID)
	}
	if k.Scope != "" {
		details += ", " + k.Scope
	}
	if owner := k.Owner(); owner != "" {
		details += ", " + owner
	}
	return details
}

type DeleteKeyResult struct {
	CleanupPending bool `json:"cleanup_pending"`
}

type deleteKeyResponse struct {
	CleanupPending       bool     `json:"cleanup_pending"`
	UnreachableEndpoints []string `json:"unreachable_endpoints,omitempty"`
}

type CreateKeyInput struct {
	Scope        string `json:"scope,omitempty"`
	Name         string `json:"name,omitempty"`
	DailyQuota   *int   `json:"daily_quota,omitempty"`
	MonthlyQuota *int   `json:"monthly_quota,omitempty"`
}

type UpdateKeyInput struct {
	Name         *string `json:"name,omitempty"`
	Enabled      *bool   `json:"enabled,omitempty"`
	DailyQuota   *int    `json:"daily_quota,omitempty"`
	MonthlyQuota *int    `json:"monthly_quota,omitempty"`
}

type KeysAPI struct {
	client *Client
}

func NewKeysAPI(client *Client) *KeysAPI {
	return &KeysAPI{client: client}
}

func (k *KeysAPI) List() ([]APIKey, error) {
	var keys []APIKey
	err := k.client.Get(apiKeysBasePath, nil, &keys)
	return keys, err
}

func (k *KeysAPI) Create(input CreateKeyInput) (*APIKey, error) {
	var key APIKey
	err := k.client.Post(apiKeysBasePath, input, &key)
	return &key, err
}

// Update sends the full key settings, starting from current, because the
// API replaces every field.
func (k *KeysAPI) Update(current APIKey, input UpdateKeyInput) (*APIKey, error) {
	payload := struct {
		Name         string `json:"name"`
		Enabled      bool   `json:"enabled"`
		DailyQuota   *int   `json:"daily_quota"`
		MonthlyQuota *int   `json:"monthly_quota"`
	}{
		Name:         current.Name,
		Enabled:      current.Enabled,
		DailyQuota:   current.DailyQuota,
		MonthlyQuota: current.MonthlyQuota,
	}

	if input.Name != nil {
		payload.Name = *input.Name
	}
	if input.Enabled != nil {
		payload.Enabled = *input.Enabled
	}
	if input.DailyQuota != nil {
		payload.DailyQuota = input.DailyQuota
	}
	if input.MonthlyQuota != nil {
		payload.MonthlyQuota = input.MonthlyQuota
	}

	path := keyPath(current.Reference())
	var key APIKey
	err := k.client.Post(path, payload, &key)
	if err != nil && isTimeoutError(err) {
		err = k.client.Post(path, payload, &key)
	}
	return &key, err
}

func (k *KeysAPI) Delete(key Secret) (*DeleteKeyResult, error) {
	result := &deleteKeyResponse{}
	statusCode, err := k.client.DeleteWithStatus(keyPath(key), result)
	if err != nil {
		return nil, err
	}
	return &DeleteKeyResult{
		CleanupPending: result.CleanupPending || statusCode == 202,
	}, nil
}

// Rotate gives key a new value and returns the updated key. The old value
// stops working at once. Unlike Update, a timeout is not retried: the first
// request may have rotated the key, so a retry by ID could rotate it again.
func (k *KeysAPI) Rotate(key Secret) (*APIKey, error) {
	var rotated APIKey
	if err := k.client.Post(keyPath(key)+"/rotate", nil, &rotated); err != nil {
		return nil, err
	}
	if !rotated.APIKey.Usable() {
		return nil, ErrRotateNoKey
	}
	return &rotated, nil
}

// ErrRotateNoKey means the API answered the rotate request with success but
// without the new key value, so the outcome is unknown.
var ErrRotateNoKey = errors.New("the API reported success but returned no new key value")

func (k *KeysAPI) Enable(current APIKey) (*APIKey, error) {
	enabled := true
	return k.Update(current, UpdateKeyInput{Enabled: &enabled})
}

func (k *KeysAPI) Disable(current APIKey) (*APIKey, error) {
	enabled := false
	return k.Update(current, UpdateKeyInput{Enabled: &enabled})
}

// Find returns the one key that matches selector.
func (k *KeysAPI) Find(selector string) (APIKey, error) {
	keys, err := k.List()
	if err != nil {
		return APIKey{}, err
	}
	return FindKey(keys, selector)
}

// KeyLookupError reports a selector that matches no key or more than one.
type KeyLookupError struct {
	Ambiguous  bool
	Candidates []string
}

func (e *KeyLookupError) Error() string {
	if e.Ambiguous {
		return "more than one API key matches"
	}
	return "no API key matches that ID, name or value"
}

// FindKey treats a numeric name that also matches another ID as ambiguous.
// Accept both the CLI mask from creation and the server mask from later reads.
func FindKey(keys []APIKey, selector string) (APIKey, error) {
	selector = strings.TrimSpace(selector)
	mask := strings.ReplaceAll(selector, "…", "****")
	var matches []APIKey
	for _, key := range keys {
		idMatch := key.ID > 0 && strconv.FormatInt(key.ID, 10) == selector
		if idMatch || selector != "" && (strings.EqualFold(strings.TrimSpace(key.Name), selector) ||
			strings.ReplaceAll(key.APIKey.Masked(), "…", "****") == mask || key.APIKey.Reveal() == selector) {
			matches = append(matches, key)
		}
	}
	switch len(matches) {
	case 1:
		key := matches[0]
		if key.ID <= 0 && !key.Exportable() {
			return APIKey{}, errors.New("the API returned a masked key without an ID")
		}
		return key, nil
	case 0:
		return APIKey{}, &KeyLookupError{}
	default:
		candidates := make([]string, 0, len(matches))
		for _, key := range matches {
			candidates = append(candidates, fmt.Sprintf("%s (%s)", key.Name, key.Details()))
		}
		return APIKey{}, &KeyLookupError{Ambiguous: true, Candidates: candidates}
	}
}

func keyPath(key Secret) string {
	return fmt.Sprintf("%s/%s", apiKeysBasePath, key.Reveal())
}

func isTimeoutError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
