package cmd

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/portuber/portato/internal/mcp"
)

var mcpCmd = &cobra.Command{
	Use:           "mcp",
	Short:         "Run a stdio MCP server exposing read-only tuber tools",
	Args:          cobra.NoArgs,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE:          mcpRunE,
}

func mcpRunE(cmd *cobra.Command, _ []string) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := mcp.New(mcp.Options{
		In:      cmd.InOrStdin(),
		Out:     cmd.OutOrStdout(),
		Version: version,
		Dial: func() (mcp.DaemonClient, error) {
			return dialDaemon()
		},
	})
	return srv.Serve(ctx)
}
