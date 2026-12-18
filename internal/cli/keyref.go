package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dwellir-public/cli/internal/api"
	"github.com/dwellir-public/cli/internal/output"
)

// maskedKeysNotice goes with every output that used to print full keys, so
// an agent or a person learns how to use a key without printing it.
const maskedKeysNotice = "API keys are masked. For organization keys, run 'dwellir keys copy <name>' or 'dwellir keys env <name>'. " +
	"Save personal keys with --env-file .env when you create or rotate them."

const deletedKeyNotice = "Requests that use the deleted key now fail. Create a replacement with 'dwellir keys create --name <name> --env-file .env'. " +
	"Add --scope personal for a personal key."

const endpointKeyNotice = "Replace the <key> placeholder at runtime with DWELLIR_API_KEY. Save an organization key with 'dwellir keys env <name>' " +
	"or a personal key at creation or rotation. Run 'dwellir project setup --help' to configure URLs."

const grpcKeyNotice = "A gRPC target contains no API key. Dial the target with TLS and send the key in the x-api-key metadata header."

// withNotice attaches notice when show is true.
func withNotice(data interface{}, show bool, notice string) interface{} {
	if !show {
		return data
	}
	return output.Notice{Data: data, Text: notice}
}

// keySelectorArg accepts exactly one key selector and explains how to find one.
func keySelectorArg(example string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) == 1 {
			return nil
		}
		message := "Missing required argument <key>."
		if len(args) > 1 {
			message = fmt.Sprintf("Expected one key selector, got %d arguments.", len(args))
		}
		return getFormatter().Error("validation_error", message,
			"Pass a key ID, name, masked value or full organization key. "+
				"Run 'dwellir keys list' to see key IDs.\nExample: "+example)
	}
}

func findKey(client *api.Client, selector string) (api.APIKey, error) {
	key, err := api.NewKeysAPI(client).Find(selector)
	if err != nil {
		return api.APIKey{}, formatKeyLookupError(err)
	}
	return key, nil
}

func formatKeyLookupError(err error) error {
	var lookupErr *api.KeyLookupError
	if !errors.As(err, &lookupErr) {
		return formatCommandError(err)
	}
	if lookupErr.Ambiguous {
		return getFormatter().Error(
			"validation_error",
			lookupErr.Error(),
			"Matching keys: "+strings.Join(lookupErr.Candidates, ", ")+
				". Select a unique ID or masked value.",
		)
	}
	return getFormatter().Error("not_found", lookupErr.Error(),
		"Pass a key ID, name, masked value or full organization key. Run 'dwellir keys list' to see key IDs.")
}

// keyFilterValue turns a key name or masked value from a filter flag into
// an ID or organization key. A selector that matches no current key
// passes through, so usage of a deleted key can still be filtered by value.
func keyFilterValue(client *api.Client, selector string) (string, error) {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return "", nil
	}
	key, err := api.NewKeysAPI(client).Find(selector)
	var lookupErr *api.KeyLookupError
	if errors.As(err, &lookupErr) && !lookupErr.Ambiguous && !strings.ContainsAny(selector, "*…") {
		return api.NewSecret(selector).Reveal(), nil
	}
	if err != nil {
		return "", formatKeyLookupError(err)
	}
	return key.Reference().Reveal(), nil
}

// Prefer IDs because two personal keys can have the same mask. Older
// responses only carry a value. Leave ambiguous values unnamed.
func keyNames(client *api.Client) func(int64, api.Secret) string {
	keys, _ := api.NewKeysAPI(client).List()
	byID := make(map[int64]string)
	byValue := make(map[api.Secret]string)
	for _, key := range keys {
		if key.ID > 0 {
			byID[key.ID] = key.Name
		}
		if _, found := byValue[key.APIKey]; found {
			byValue[key.APIKey] = ""
		} else {
			byValue[key.APIKey] = key.Name
		}
	}
	return func(id int64, value api.Secret) string {
		if name, ok := byID[id]; ok {
			return name
		}
		return byValue[value]
	}
}

func nameErrorLogs(client *api.Client, rows []api.ErrorLog) []api.ErrorLog {
	if len(rows) == 0 {
		return rows
	}
	names := keyNames(client)
	for i := range rows {
		rows[i].APIKeyName = names(rows[i].APIKeyID, rows[i].APIKey)
	}
	return rows
}

func nameKeyFacets(client *api.Client, facets *api.ErrorFacets) *api.ErrorFacets {
	if facets == nil || len(facets.APIKeys) == 0 {
		return facets
	}
	names := keyNames(client)
	for i := range facets.APIKeys {
		facets.APIKeys[i].Name = names(facets.APIKeys[i].APIKeyID, facets.APIKeys[i].Value)
	}
	return facets
}
