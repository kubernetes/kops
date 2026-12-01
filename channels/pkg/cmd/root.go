/*
Copyright 2019 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package cmd

import (
	"context"
	goflag "flag"
	"io"

	"github.com/spf13/cobra"
)

func Execute(ctx context.Context, f *ChannelsFactory, out io.Writer) error {
	cmd := NewCmdRoot(f, out)

	goflag.Set("logtostderr", "true")
	goflag.CommandLine.Parse([]string{})
	return cmd.ExecuteContext(ctx)
}

func NewCmdRoot(f *ChannelsFactory, out io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:           "channels",
		Short:         "channels applies software from a channel",
		SilenceErrors: true,
		SilenceUsage:  true,
	}

	cmd.PersistentFlags().AddGoFlagSet(goflag.CommandLine)

	// create subcommands
	cmd.AddCommand(NewCmdApply(f, out))
	cmd.AddCommand(NewCmdGet(f, out))

	return cmd
}
