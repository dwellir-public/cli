package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dwellir-public/cli/internal/api"
	"github.com/dwellir-public/cli/internal/config"
	"github.com/dwellir-public/cli/internal/output"
)

var (
	keyName                         string
	keyDailyQuota                   int
	keyMonthlyQuota                 int
	keyScope                        string
	createEnv, rotateEnv, exportEnv keyDestination
	keyRotateYes                    bool
	keyDeleteYes                    bool
)

// stdinIsTerminal reports whether a command can ask for confirmation.
var stdinIsTerminal = func() bool {
	return term.IsTerminal(int(os.Stdin.Fd()))
}

var envVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var keysCmd = &cobra.Command{
	Use:   "keys",
	Short: "Manage API keys",
	Long: `Manage API keys.

The CLI masks every key. Select a key by ID, name, masked value or
full organization key. Members can manage organization keys and their
own personal keys. Admins and owners can manage all keys.

Save personal keys during creation or rotation with --env-file .env.
Only organization keys support later export with keys copy, keys env
or project setup --key-name.`,
}

var keysListCmd = &cobra.Command{
	Use:   "list",
	Short: "List all API keys",
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := newAPIClient()
		if err != nil {
			return getFormatter().Error("not_authenticated", err.Error(), "")
		}
		keys, err := api.NewKeysAPI(client).List()
		if err != nil {
			return formatCommandError(err)
		}
		return getFormatter().Success("keys.list", withNotice(keys, len(keys) > 0, maskedKeysNotice))
	},
}

var keysCreateCmd = &cobra.Command{
	Use:     "create",
	Short:   "Create an organization or personal API key",
	Example: "  dwellir keys create --name dev --scope personal --env-file .env",
	Args: func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 {
			return getFormatter().Error(
				"validation_error",
				fmt.Sprintf("Unexpected arguments for keys create (got %d).", len(args)),
				"Example: dwellir keys create --name \"CI key\"",
			)
		}
		if !cmd.Flags().Changed("name") || strings.TrimSpace(keyName) == "" {
			return getFormatter().Error(
				"validation_error",
				"Missing required flag --name.",
				"Example: dwellir keys create --name \"CI key\"",
			)
		}
		return nil
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := validateKeyScope(keyScope); err != nil {
			return err
		}
		if err := createEnv.validate(cmd, keyScope == "personal"); err != nil {
			return err
		}
		client, err := newAPIClient()
		if err != nil {
			return getFormatter().Error("not_authenticated", err.Error(), "")
		}
		input := api.CreateKeyInput{Name: strings.TrimSpace(keyName), Scope: keyScope}
		if keyDailyQuota > 0 {
			input.DailyQuota = &keyDailyQuota
		}
		if keyMonthlyQuota > 0 {
			input.MonthlyQuota = &keyMonthlyQuota
		}
		key, err := api.NewKeysAPI(client).Create(input)
		if err != nil {
			return formatCommandError(err)
		}
		return createEnv.finish("keys.create", key, maskedKeysNotice)
	},
}

var keysUpdateCmd = &cobra.Command{
	Use:   "update <key>",
	Short: "Update an API key",
	Args:  keySelectorArg(`dwellir keys update old-name --name "My Key"`),
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := newAPIClient()
		if err != nil {
			return getFormatter().Error("not_authenticated", err.Error(), "")
		}
		current, err := findKey(client, args[0])
		if err != nil {
			return err
		}
		input := api.UpdateKeyInput{}
		if cmd.Flags().Changed("name") {
			input.Name = &keyName
		}
		if cmd.Flags().Changed("daily-quota") {
			input.DailyQuota = &keyDailyQuota
		}
		if cmd.Flags().Changed("monthly-quota") {
			input.MonthlyQuota = &keyMonthlyQuota
		}
		key, err := api.NewKeysAPI(client).Update(current, input)
		if err != nil {
			return formatCommandError(err)
		}
		return getFormatter().Success("keys.update", output.Notice{Data: key, Text: maskedKeysNotice})
	},
}

var keysDeleteCmd = &cobra.Command{
	Use:   "delete <key>",
	Short: "Delete an API key",
	Long: `Delete an API key.

Deleting cannot be undone. Every application that uses the key loses
access at once.

Deleting needs confirmation: pass --yes, or pass --human in a terminal to
be asked first. Without either, the command deletes nothing.

Example:
  dwellir keys delete ci-key --human
  dwellir keys delete ci-key --yes --json`,
	Args: keySelectorArg("dwellir keys delete ci-key --yes"),
	RunE: withRenderedExitCodes(func(cmd *cobra.Command, args []string) error {
		// Same rule as keys rotate: prompt only in an explicit --human run.
		canPrompt := humanOutput && isHumanOutput() && stdinIsTerminal()
		if !keyDeleteYes && !canPrompt {
			return getFormatter().Error("validation_error",
				"Deleting an API key needs confirmation.",
				"Deleting cannot be undone, and every application that uses the key loses access at once. "+
					"Pass --yes to confirm, or --human in a terminal to be asked, for example: dwellir keys delete <name> --yes")
		}
		client, err := newAPIClient()
		if err != nil {
			return getFormatter().Error("not_authenticated", err.Error(), "")
		}
		key, err := findKey(client, args[0])
		if err != nil {
			return err
		}
		if !keyDeleteYes {
			confirmed, err := confirmPrompt(cmd, fmt.Sprintf(
				"Delete API key %q (%s)? This cannot be undone, and every application that uses it loses access at once. [y/N]: ",
				key.Name, key.Details()))
			if err != nil {
				return formatCommandError(err)
			}
			if !confirmed {
				return getFormatter().Success("keys.delete", map[string]interface{}{
					"name": key.Name, "key": key.APIKey.Masked(), "status": "cancelled",
				})
			}
		}
		result, err := api.NewKeysAPI(client).Delete(key.Reference())
		if err != nil {
			return formatCommandError(err)
		}
		return getFormatter().Success("keys.delete", output.Notice{Data: deleteSuccessPayload(key, result), Text: deletedKeyNotice})
	}),
}

func deleteSuccessPayload(key api.APIKey, result *api.DeleteKeyResult) map[string]interface{} {
	payload := map[string]interface{}{"key": key.APIKey.Masked(), "name": key.Name, "status": "deleted"}
	if result != nil && result.CleanupPending {
		payload["status"] = "cleanup_pending"
	}
	return payload
}

const rotatedKeyNotice = "The old key value no longer works. Update every client that used it. " +
	"The new value is masked and is never printed. To use it, run 'dwellir keys copy <name>' to copy it to the clipboard, " +
	"or 'dwellir keys env <name> --replace' to update DWELLIR_API_KEY in .env."

var keysRotateCmd = &cobra.Command{
	Use:   "rotate <key>",
	Short: "Give an API key a new value",
	Long: `Give an API key a new value.

The old value stops working at once. Every client that still uses it fails
until you give it the new value. The key keeps its name, quotas, enabled
state and IP whitelists.

Rotating needs confirmation: pass --yes, or pass --human in a terminal
to be asked first. Without either, the command rotates nothing.

Personal keys require --env-file .env to save the new value now.
Add --replace to overwrite an existing variable. Update any URLs that
contain the old key. You can also export organization keys later.
  dwellir keys copy <name>             Copy the new key to the clipboard
  dwellir keys env <name> --replace    Update DWELLIR_API_KEY in .env

Example:
  dwellir keys rotate 42 --env-file .env --replace --yes
  dwellir keys rotate ci-key --yes --json`,
	Args: keySelectorArg("dwellir keys rotate ci-key"),
	RunE: withRenderedExitCodes(func(cmd *cobra.Command, args []string) error {
		// AGENTS.md allows a prompt only in an explicit --human run. Human is
		// also the default format, so the flag itself must be set: a plain
		// run never waits for input.
		canPrompt := humanOutput && isHumanOutput() && stdinIsTerminal()
		if !keyRotateYes && !canPrompt {
			return getFormatter().Error("validation_error",
				"Rotating a key needs confirmation.",
				"The current key value stops working at once, and every client that still uses it fails. "+
					"Pass --yes to confirm, or --human in a terminal to be asked, for example: dwellir keys rotate <name> --yes")
		}
		client, err := newAPIClient()
		if err != nil {
			return getFormatter().Error("not_authenticated", err.Error(), "")
		}
		key, err := findKey(client, args[0])
		if err != nil {
			return err
		}
		if err := rotateEnv.validate(cmd, !key.Exportable()); err != nil {
			return err
		}
		if !keyRotateYes {
			confirmed, err := confirmRotate(cmd, key)
			if err != nil {
				return formatCommandError(err)
			}
			if !confirmed {
				return getFormatter().Success("keys.rotate", map[string]interface{}{
					"name": key.Name, "key": key.APIKey.Masked(), "status": "cancelled",
				})
			}
		}
		rotated, err := api.NewKeysAPI(client).Rotate(key.Reference())
		if err != nil {
			return formatRotateError(err, key)
		}
		return rotateEnv.finish("keys.rotate", rotated, rotatedKeyNotice)
	}),
}

func confirmRotate(cmd *cobra.Command, key api.APIKey) (bool, error) {
	return confirmPrompt(cmd, fmt.Sprintf(
		"Rotate API key %q (%s)? The current value stops working at once, and every client that still uses it will fail. [y/N]: ",
		key.Name, key.Details()))
}

// confirmPrompt writes prompt to stderr and reports whether the answer is yes.
// An empty answer or end of input means no.
func confirmPrompt(cmd *cobra.Command, prompt string) (bool, error) {
	_, _ = fmt.Fprint(cmd.ErrOrStderr(), prompt)
	line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

// formatRotateError reports a failed rotation. A 4xx answer means the API
// refused the request, so the key did not change. Anything else (a 5xx, a
// lost response, a success without the new value) may come after the key
// rotated, so the hint says to check the key list instead of retrying: a
// retry by name would rotate the new value too.
func formatRotateError(err error, key api.APIKey) error {
	var apiErr *api.APIError
	isAPIErr := errors.As(err, &apiErr)
	if isAPIErr && apiErr.StatusCode < 500 {
		return formatCommandError(err)
	}
	code, message := "error", err.Error()
	switch {
	case isAPIErr:
		code, message = "api_error", fmt.Sprintf("Request failed with HTTP %d.", apiErr.StatusCode)
	case strings.HasPrefix(err.Error(), "request failed"):
		code = "network_error"
	}
	help := fmt.Sprintf("The key may have rotated anyway. Do not retry yet. Run 'dwellir keys list' and check whether %q still shows %s. ", key.Name, key.APIKey.Masked())
	if !key.Exportable() {
		help += "If it changed, rotate again with --env-file .env to save a new value."
	} else {
		help += "If it changed, use 'dwellir keys copy " + key.Name + "' to get it."
	}
	return getFormatter().Error(code, message, help)
}

var keysEnableCmd = &cobra.Command{
	Use:   "enable <key>",
	Short: "Enable an API key",
	Args:  keySelectorArg("dwellir keys enable ci-key"),
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := newAPIClient()
		if err != nil {
			return getFormatter().Error("not_authenticated", err.Error(), "")
		}
		current, err := findKey(client, args[0])
		if err != nil {
			return err
		}
		key, err := api.NewKeysAPI(client).Enable(current)
		if err != nil {
			return formatCommandError(err)
		}
		return getFormatter().Success("keys.enable", output.Notice{Data: key, Text: maskedKeysNotice})
	},
}

var keysDisableCmd = &cobra.Command{
	Use:   "disable <key>",
	Short: "Disable an API key",
	Args:  keySelectorArg("dwellir keys disable ci-key"),
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := newAPIClient()
		if err != nil {
			return getFormatter().Error("not_authenticated", err.Error(), "")
		}
		current, err := findKey(client, args[0])
		if err != nil {
			return err
		}
		key, err := api.NewKeysAPI(client).Disable(current)
		if err != nil {
			return formatCommandError(err)
		}
		return getFormatter().Success("keys.disable", output.Notice{Data: key, Text: maskedKeysNotice})
	},
}

var keysCopyCmd = &cobra.Command{
	Use:   "copy <key>",
	Short: "Copy an organization key to the clipboard without printing it",
	Args:  keySelectorArg("dwellir keys copy ci-key"),
	RunE: func(cmd *cobra.Command, args []string) error {
		client, err := newAPIClient()
		if err != nil {
			return getFormatter().Error("not_authenticated", err.Error(), "")
		}
		key, err := findKey(client, args[0])
		if err != nil {
			return err
		}
		if err := requireExportableKey(key); err != nil {
			return err
		}
		tool, err := copyToClipboard(key.APIKey.Reveal())
		if err != nil {
			return getFormatter().Error("clipboard_unavailable", "Could not copy the key: "+err.Error()+".", clipboardHelp)
		}
		return getFormatter().Success("keys.copy", map[string]interface{}{
			"name": key.Name, "key": key.APIKey.Masked(), "copied_with": tool,
		})
	},
}

var keysEnvCmd = &cobra.Command{
	Use:   "env <key>",
	Short: "Write an organization key to an environment file without printing it",
	Long: `Write an organization key to an environment file without printing it.

The file gets mode 0600 and an ignore rule in .gitignore. Files that Git
tracks are rejected. An existing variable needs --replace.

Example:
  dwellir keys env my-key
  dwellir keys env my-key --env-file .env.local --var MY_DWELLIR_KEY`,
	Args: keySelectorArg("dwellir keys env ci-key"),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := exportEnv.validate(cmd, true); err != nil {
			return err
		}
		client, err := newAPIClient()
		if err != nil {
			return getFormatter().Error("not_authenticated", err.Error(), "")
		}
		key, err := findKey(client, args[0])
		if err != nil {
			return err
		}
		if err := requireExportableKey(key); err != nil {
			return err
		}
		if err := exportEnv.write(key.APIKey); err != nil {
			return getFormatter().Error("configuration_error", err.Error(), projectEnvHelp)
		}
		return getFormatter().Success("keys.env", map[string]interface{}{
			"name": key.Name, "key": key.APIKey.Masked(), "file": exportEnv.file, "variable": exportEnv.variable,
		})
	},
}

func validateKeyScope(scope string) error {
	if scope != "organization" && scope != "personal" {
		return getFormatter().Error("validation_error", "Invalid key scope.", "Use --scope organization or --scope personal.")
	}
	return nil
}

func requireExportableKey(key api.APIKey) error {
	if !key.Exportable() {
		return getFormatter().Error("validation_error", "The key list does not contain this secret.",
			"Use the saved value. If you lost it, rotate with --env-file .env. Rotation revokes the old value.")
	}
	return nil
}

type keyDestination struct {
	file, variable string
	replace        bool
}

func (d *keyDestination) flags(cmd *cobra.Command, file string) {
	help := "Save to .env or .env.local"
	if file == "" {
		help += " (required for personal keys)"
	}
	cmd.Flags().StringVar(&d.file, "env-file", file, help)
	cmd.Flags().StringVar(&d.variable, "var", "DWELLIR_API_KEY", "Variable name in the environment file")
	cmd.Flags().BoolVar(&d.replace, "replace", false, "Replace an existing value")
}

// Check known conflicts before requesting a secret that cannot be read again.
func (d keyDestination) validate(cmd *cobra.Command, required bool) error {
	if d.file == "" {
		if required || cmd.Flags().Changed("env-file") || cmd.Flags().Changed("var") || d.replace {
			return getFormatter().Error("validation_error", "A destination is required to save the key.",
				"Pass --env-file .env or --env-file .env.local. Personal secrets are available only during creation and rotation.")
		}
		return nil
	}
	if !envVarName.MatchString(d.variable) {
		return getFormatter().Error("validation_error", "Invalid variable name for --var.", "Use letters, digits and underscores, for example DWELLIR_API_KEY.")
	}
	if err := config.ValidateEnvValues(".", d.file, map[string]string{d.variable: ""}, d.replace); err != nil {
		return getFormatter().Error("configuration_error", err.Error(), projectEnvHelp)
	}
	if err := validateUntrackedEnv(".", d.file); err != nil {
		return getFormatter().Error("validation_error", err.Error(), "Use an untracked .env or .env.local file.")
	}
	return nil
}

func (d keyDestination) write(secret api.Secret) error {
	if !secret.Usable() {
		return errors.New("the API did not return a usable secret")
	}
	return config.WriteProjectEnv(".", d.file, map[string]string{d.variable: secret.Reveal()}, d.replace)
}

func (d keyDestination) finish(command string, key *api.APIKey, notice string) error {
	if d.file != "" {
		if err := d.write(key.APIKey); err != nil {
			return getFormatter().Error("configuration_error", "The key changed but could not be saved. "+err.Error(),
				"Fix the destination. For an organization key, run 'dwellir keys env <id>'. "+
					"For a personal key, rotate again with --env-file to save a new value.")
		}
		notice = fmt.Sprintf("Saved %s in %s.", d.variable, d.file)
		if command == "keys.rotate" {
			notice += " The old value no longer works. Update any URLs and clients that used it."
		}
	}
	return getFormatter().Success(command, output.Notice{Data: key, Text: notice})
}

func init() {
	keysCreateCmd.Flags().StringVar(&keyName, "name", "", "Key name (required)")
	keysCreateCmd.Flags().IntVar(&keyDailyQuota, "daily-quota", 0, "Daily request quota")
	keysCreateCmd.Flags().IntVar(&keyMonthlyQuota, "monthly-quota", 0, "Monthly request quota")

	keysUpdateCmd.Flags().StringVar(&keyName, "name", "", "New key name")
	keysUpdateCmd.Flags().IntVar(&keyDailyQuota, "daily-quota", 0, "Daily request quota")
	keysUpdateCmd.Flags().IntVar(&keyMonthlyQuota, "monthly-quota", 0, "Monthly request quota")

	keysCreateCmd.Flags().StringVar(&keyScope, "scope", "organization", "Key scope (organization or personal)")
	createEnv.flags(keysCreateCmd, "")
	rotateEnv.flags(keysRotateCmd, "")
	exportEnv.flags(keysEnvCmd, ".env")

	keysRotateCmd.Flags().BoolVarP(&keyRotateYes, "yes", "y", false, "Skip the confirmation prompt")
	keysDeleteCmd.Flags().BoolVarP(&keyDeleteYes, "yes", "y", false, "Skip the confirmation prompt")

	keysCmd.AddCommand(keysListCmd, keysCreateCmd, keysUpdateCmd, keysDeleteCmd, keysRotateCmd, keysEnableCmd, keysDisableCmd, keysCopyCmd, keysEnvCmd)
	rootCmd.AddCommand(keysCmd)
}
