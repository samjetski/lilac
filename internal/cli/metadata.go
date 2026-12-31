// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"errors"
	"fmt"

	"github.com/samjetski/lilac/internal/app"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/spf13/cobra"
)

func newGatewayMetadata(opts *options) *cobra.Command {
	var o gateway.MetadataOptions
	var apply bool
	c := &cobra.Command{Use: "refresh-metadata --model ALIAS --source PROVIDER", Short: "Preview or update native model_info using upstream evidence", Args: cobra.NoArgs}
	c.Flags().StringVar(&o.Alias, "model", "", "Public alias with one native deployment")
	c.Flags().StringVar(&o.Source, "source", "", "Metadata source: anthropic, foundry or omlx")
	c.Flags().StringVar(&o.Group, "resource-group", "", "Resource group for the deployed Foundry account")
	c.Flags().StringVar(&o.Subscription, "subscription", "", "Azure subscription (default: current az subscription)")
	c.Flags().BoolVar(&o.Replace, "replace-existing", false, "Replace differing existing fields; the default fills only missing fields")
	c.Flags().BoolVar(&apply, "apply", false, "Write the planned native metadata without reloading the gateway")
	c.RunE = func(c *cobra.Command, _ []string) error {
		if o.Alias == "" || (o.Source != "omlx" && o.Source != "anthropic" && o.Source != "foundry") {
			return errors.New("specify --model and --source anthropic, foundry or omlx")
		}
		if o.Source != "foundry" && (o.Subscription != "" || o.Group != "") {
			return errors.New("--resource-group and --subscription require --source foundry")
		}
		dir, err := gatewayDir(c, opts)
		if err != nil {
			return err
		}
		p, err := (app.Service{Dir: dir}).RefreshNativeMetadata(c.Context(), o, apply)
		if err != nil {
			return err
		}
		if opts.json {
			return writeJSON(c.OutOrStdout(), struct {
				gateway.NativeMetadata
				Apply bool `json:"apply"`
			}{p, apply})
		}
		fmt.Fprintf(c.OutOrStdout(), "%s (%s/%s), apply=%t\n", p.Alias, p.Source, p.Upstream, apply)
		for _, field := range p.Fields {
			fmt.Fprintf(c.OutOrStdout(), "  %s: %s (existing: %v; upstream: %v)\n", field.Field, field.Action, field.Before, field.Value)
		}
		return nil
	}
	return c
}
