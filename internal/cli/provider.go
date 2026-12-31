// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"fmt"

	"github.com/samjetski/lilac/internal/gateway"
	"github.com/spf13/cobra"
)

func newProvider(opts *options) *cobra.Command {
	provider := &cobra.Command{Use: "provider", Short: "Inspect upstream providers"}
	models := &cobra.Command{Use: "models", Short: "List models available to the upstream account"}
	models.AddCommand(&cobra.Command{Use: "anthropic", Short: "List Anthropic API models without sending a message", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		dir, err := gatewayDir(c, opts)
		if err != nil {
			return err
		}
		list, err := gateway.ListAnthropicModels(c.Context(), dir)
		if err != nil {
			return err
		}
		if opts.json {
			return writeJSON(c.OutOrStdout(), list)
		}
		for _, m := range list {
			fmt.Fprintf(c.OutOrStdout(), "%s\t%s\n", m.ID, m.DisplayName)
		}
		return nil
	}})
	var account, group, subscription, base string
	foundry := &cobra.Command{Use: "foundry", Short: "List an Azure AI Foundry account's deployments using az login", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		rows, err := gateway.ListFoundryModels(c.Context(), group, account, subscription)
		if err != nil {
			return err
		}
		return showDiscovered(c, opts, rows)
	}}
	foundry.Flags().StringVar(&group, "resource-group", "", "Azure resource group")
	foundry.Flags().StringVar(&account, "account", "", "Azure AI services account")
	foundry.Flags().StringVar(&subscription, "subscription", "", "Azure subscription (default: current az subscription)")
	omlx := &cobra.Command{Use: "omlx", Short: "List the oMLX server's advertised models and context windows", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		dir, err := gatewayDir(c, opts)
		if err != nil {
			return err
		}
		rows, err := gateway.ListOMLXModels(c.Context(), dir, base)
		if err != nil {
			return err
		}
		return showDiscovered(c, opts, rows)
	}}
	omlx.Flags().StringVar(&base, "base-url", "", "oMLX API base (default: OMLX_LOCAL_API_BASE)")
	models.AddCommand(foundry, omlx)
	provider.AddCommand(models)
	return provider
}

func showDiscovered(c *cobra.Command, opts *options, rows []gateway.DiscoveredModel) error {
	if opts.json {
		return writeJSON(c.OutOrStdout(), rows)
	}
	for _, m := range rows {
		fmt.Fprint(c.OutOrStdout(), m.ID)
		for _, field := range []struct{ name, value string }{{"model", m.Model}, {"version", m.Version}, {"state", m.State}, {"type", m.Type}} {
			if field.value != "" {
				fmt.Fprintf(c.OutOrStdout(), "\t%s=%s", field.name, field.value)
			}
		}
		if m.Context > 0 {
			fmt.Fprintf(c.OutOrStdout(), "\tcontext=%d", m.Context)
		}
		if m.Chat != nil {
			fmt.Fprintf(c.OutOrStdout(), "\tchat=%t", *m.Chat)
		}
		fmt.Fprintln(c.OutOrStdout())
	}
	return nil
}
