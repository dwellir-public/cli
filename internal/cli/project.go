package cli

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dwellir-public/cli/internal/api"
	"github.com/dwellir-public/cli/internal/config"
)

type projectOptions struct {
	chain, network, nodeType, keyName, createKey, scope, envFile string
	replace                                                      bool
	dailyQuota, monthlyQuota                                     int
}

func newProjectCommand() *cobra.Command {
	options := &projectOptions{}
	root := &cobra.Command{Use: "project", Short: "Configure a project without printing credentials"}
	setup := &cobra.Command{
		Use: "setup", Short: "Write a project key and endpoint URLs to an environment file", Args: cobra.NoArgs,
		RunE: withRenderedExitCodes(options.run),
	}
	setup.Flags().StringVar(&options.chain, "chain", "", "Chain name or slug")
	setup.Flags().StringVar(&options.network, "network", "", "Network name")
	setup.Flags().StringVar(&options.nodeType, "node-type", "", "Endpoint node type")
	setup.Flags().StringVar(&options.keyName, "key-name", "", "Name of an enabled organization key")
	setup.Flags().StringVar(&options.createKey, "create-key", "", "Create a named key or reuse an enabled organization key")
	setup.Flags().StringVar(&options.scope, "scope", "organization", "Scope for --create-key (organization or personal)")
	setup.Flags().StringVar(&options.envFile, "env-file", ".env", "Environment file: .env or .env.local")
	setup.Flags().BoolVar(&options.replace, "replace", false, "Replace existing Dwellir environment values")
	setup.Flags().IntVar(&options.dailyQuota, "daily-quota", 0, "Daily request quota for a new key")
	setup.Flags().IntVar(&options.monthlyQuota, "monthly-quota", 0, "Monthly request quota for a new key")
	root.AddCommand(setup)
	return root
}

func (options *projectOptions) validate(cmd *cobra.Command) error {
	options.keyName = strings.TrimSpace(options.keyName)
	options.createKey = strings.TrimSpace(options.createKey)
	if options.chain == "" || options.network == "" || (options.keyName == "") == (options.createKey == "") {
		return getFormatter().Error("validation_error", "Specify --chain, --network, and exactly one of --key-name or --create-key.", "Run dwellir project setup --help")
	}
	if options.createKey == "" && cmd.Flags().Changed("scope") {
		return getFormatter().Error("validation_error", "--scope applies only to --create-key.", "Use --key-name with an organization key.")
	}
	if err := validateKeyScope(options.scope); err != nil {
		return err
	}
	if options.dailyQuota < 0 || options.monthlyQuota < 0 {
		return getFormatter().Error("validation_error", "Quotas cannot be negative.", "Pass 0 for no quota, or a positive number.")
	}
	if options.createKey == "" && (cmd.Flags().Changed("daily-quota") || cmd.Flags().Changed("monthly-quota")) {
		return getFormatter().Error("validation_error", "Quota flags apply only to --create-key.",
			"Remove --daily-quota and --monthly-quota, or change an existing key with 'dwellir keys update <name>'.")
	}
	return nil
}

func (options *projectOptions) run(cmd *cobra.Command, _ []string) error {
	if err := options.validate(cmd); err != nil {
		return err
	}

	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := validateUntrackedEnv(dir, options.envFile); err != nil {
		return getFormatter().Error("validation_error", err.Error(),
			"Credentials must not go into a file that Git tracks. Run 'git rm --cached "+options.envFile+"', or pass --env-file .env.local.")
	}
	if err := config.ValidateProjectEnv(dir, options.envFile, options.replace); err != nil {
		return getFormatter().Error("configuration_error", err.Error(), projectEnvHelp)
	}
	client, err := newAPIClient()
	if err != nil {
		return getFormatter().Error("not_authenticated", err.Error(), "")
	}
	chains, err := api.NewEndpointsAPI(client).Get(options.chain, "", options.nodeType, "", options.network)
	if err != nil {
		return formatCommandError(projectAPIError(err, "Could not retrieve endpoints."))
	}
	for i := range chains {
		chains[i].Networks = api.PreferExactNetwork(chains[i].Networks, options.network)
	}
	node, err := projectNode(chains)
	if err != nil {
		return getFormatter().Error("validation_error", err.Error(), "Choose an exact network and --node-type.")
	}
	key, err := projectKey(api.NewKeysAPI(client), options.keyName, api.CreateKeyInput{
		Name: options.createKey, Scope: options.scope,
		DailyQuota: projectQuota(cmd, "daily-quota"), MonthlyQuota: projectQuota(cmd, "monthly-quota"),
	})
	var apiErr *api.APIError
	if err != nil && !errors.As(err, &apiErr) {
		return getFormatter().Error("validation_error", err.Error(),
			"Run 'dwellir keys list' to see key names and whether each is enabled. Pass --key-name with a unique enabled key, "+
				"or --create-key <new-name>. Change quotas with 'dwellir keys update <name>'.")
	}
	if err != nil {
		return formatCommandError(err)
	}
	values := projectEnv(node, key)
	if err := config.WriteProjectEnv(dir, options.envFile, values, options.replace); err != nil {
		if options.scope == "personal" {
			return getFormatter().Error("configuration_error", "Created the personal key but could not save it. "+err.Error(),
				"Fix the destination and rotate the key with --env-file .env to save a new value.")
		}
		return getFormatter().Error("configuration_error", err.Error(), projectEnvHelp)
	}
	result := map[string]interface{}{
		"file": options.envFile, "configured": true, "https": node.HTTPS != "", "wss": node.WSS != "", "grpc": node.GRPC != "",
	}
	return getFormatter().Success("project.setup", withNotice(result, node.GRPC != "", grpcKeyNotice))
}

func projectNode(chains []api.Chain) (api.Node, error) {
	var nodes []api.Node
	var candidates []string
	for _, chain := range chains {
		for _, network := range chain.Networks {
			nodes = append(nodes, network.Nodes...)
			for _, node := range network.Nodes {
				candidates = append(candidates, fmt.Sprintf("--network %q --node-type %s", network.Name, node.NodeType.Name))
			}
		}
	}
	if len(nodes) == 0 {
		return api.Node{}, errors.New("no endpoint matches that chain, network, and node type")
	}
	if len(nodes) != 1 {
		return api.Node{}, fmt.Errorf("select exactly one endpoint; %d match: %s", len(nodes), strings.Join(candidates, "; "))
	}
	node := nodes[0]
	if node.HTTPS == "" && node.WSS == "" && node.GRPC == "" {
		return api.Node{}, errors.New("the endpoint has no supported connection URL")
	}
	if err := validateProjectURL(node.HTTPS, "https"); err != nil {
		return api.Node{}, err
	}
	if err := validateProjectURL(node.WSS, "wss"); err != nil {
		return api.Node{}, err
	}
	if err := validateProjectGRPCTarget(node.GRPC); err != nil {
		return api.Node{}, err
	}

	return node, nil
}

func projectKey(keys *api.KeysAPI, name string, input api.CreateKeyInput) (string, error) {
	if input.Name != "" {
		name = input.Name
	}
	all, err := keys.List()
	if err != nil {
		return "", projectAPIError(err, "could not list project keys")
	}
	var matches []api.APIKey
	for _, key := range all {
		if key.Name == name {
			matches = append(matches, key)
		}
	}
	if len(matches) > 1 {
		return "", errors.New("multiple keys have that name; choose a unique key name")
	}
	if len(matches) == 1 {
		if input.Scope == "personal" {
			return "", errors.New("that key name is already in use. Choose a new name to create a personal key")
		}
		return existingProjectKey(matches[0], input.Name, input.DailyQuota, input.MonthlyQuota)
	}

	if input.Name == "" {
		return "", errors.New("no key has that name")
	}
	key, err := keys.Create(input)
	if err != nil {
		return "", projectAPIError(err, "could not create project key; check account permissions")
	}
	if !key.APIKey.Usable() {
		return "", errors.New("the API did not return a usable secret for the new key")
	}
	return key.APIKey.Reveal(), nil
}

func init() { rootCmd.AddCommand(newProjectCommand()) }

const projectEnvHelp = "Use --env-file .env or --env-file .env.local. Pass --replace to overwrite existing Dwellir values. " +
	"The file and .gitignore must be regular files, not symlinks."

func validateUntrackedEnv(dir, filename string) error {
	repository := exec.Command("git", "rev-parse", "--show-toplevel")
	repository.Dir = dir
	repository.Env = append(os.Environ(), "LC_ALL=C")
	output, err := repository.CombinedOutput()
	if err != nil {
		if strings.Contains(string(output), "fatal: not a git repository") {
			return nil
		}
		return errors.New("cannot verify Git tracking; check Git installation and repository access")
	}
	tracked := exec.Command("git", "ls-files", "--error-unmatch", "--", filename)
	tracked.Dir = dir
	err = tracked.Run()
	if err == nil {
		return errors.New("the environment file is tracked by Git; untrack it before storing credentials")
	}
	var status *exec.ExitError
	if errors.As(err, &status) && status.ExitCode() == 1 {
		return nil
	}
	return errors.New("cannot verify whether Git tracks the environment file")
}

func validateProjectURL(endpoint, scheme string) error {
	if endpoint == "" {
		return nil
	}
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return errors.New("invalid endpoint URL")
	}
	if parsed.Scheme != scheme || !strings.HasSuffix(parsed.Hostname(), ".dwellir.com") || parsed.User != nil {
		return errors.New("the endpoint must be an authenticated Dwellir URL")
	}
	if !projectURLComponentsValid(parsed) {
		return errors.New("unsupported endpoint URL components")
	}
	return nil
}

// validateProjectGRPCTarget accepts only "<host>.dwellir.com:443". The target
// holds no key, path, or user information.
func validateProjectGRPCTarget(target string) error {
	if target == "" {
		return nil
	}
	parsed, err := url.Parse("//" + target)
	if err != nil || parsed.Host != target || parsed.Port() != "443" || !strings.HasSuffix(parsed.Hostname(), ".dwellir.com") {
		return errors.New("the gRPC target must be a Dwellir host on port 443")
	}
	return nil
}

func existingProjectKey(key api.APIKey, create string, daily, monthly *int) (string, error) {
	if !key.Enabled {
		return "", errors.New("the selected key is disabled")
	}
	if create != "" && (!quotaMatches(daily, key.DailyQuota) || !quotaMatches(monthly, key.MonthlyQuota)) {
		return "", errors.New("existing key quotas differ; update the key explicitly before setup")
	}
	if !key.Exportable() {
		return "", errors.New("setup cannot reuse a masked or personal key. Use the saved secret or create a new key")
	}
	return key.APIKey.Reveal(), nil
}

func quotaMatches(requested, configured *int) bool {
	if requested == nil {
		return true
	}
	if configured == nil {
		return *requested == 0
	}
	return *configured == *requested
}

func projectQuota(cmd *cobra.Command, name string) *int {
	if !cmd.Flags().Changed(name) {
		return nil
	}
	value, _ := cmd.Flags().GetInt(name)
	return &value
}

func projectAPIError(err error, message string) error {
	var apiErr *api.APIError
	if errors.As(err, &apiErr) {
		return &api.APIError{StatusCode: apiErr.StatusCode, Body: message}
	}
	return errors.New(message)
}

func projectEnv(node api.Node, key string) map[string]string {
	// The gRPC target takes no key. A gRPC client sends DWELLIR_API_KEY in the x-api-key metadata header.
	values := map[string]string{"DWELLIR_API_KEY": key, "DWELLIR_RPC_URL": "", "DWELLIR_WSS_URL": "", "DWELLIR_GRPC_TARGET": node.GRPC}
	if node.HTTPS != "" {
		values["DWELLIR_RPC_URL"] = strings.ReplaceAll(node.HTTPS, "<key>", key)
	}
	if node.WSS != "" {
		values["DWELLIR_WSS_URL"] = strings.ReplaceAll(node.WSS, "<key>", key)
	}
	return values
}

func projectURLComponentsValid(parsed *url.URL) bool {
	return parsed.RawQuery == "" && parsed.Fragment == "" && (parsed.Port() == "" || parsed.Port() == "443") && strings.Contains(parsed.Path, "<key>")
}
