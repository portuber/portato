package cmd

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/portuber/portato/internal/mcp"
)

var mcpReadOnly bool

var mcpCmd = &cobra.Command{
	Use:           "mcp",
	Short:         "Run a stdio MCP server exposing tuber tools (read-only with --readonly)",
	Args:          cobra.NoArgs,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE:          mcpRunE,
}

func init() {
	mcpCmd.Flags().BoolVar(&mcpReadOnly, "readonly", false, "serve only the read-only tools (no enable_tuber, disable_tuber, restart_tuber, add_tuber, update_tuber)")
}

func mcpRunE(cmd *cobra.Command, _ []string) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := mcp.New(mcp.Options{
		In:         cmd.InOrStdin(),
		Out:        cmd.OutOrStdout(),
		Version:    version,
		ConfigPath: cfgFile,
		ReadOnly:   mcpReadOnly,
		Dial: func() (mcp.DaemonClient, error) {
			return dialDaemon()
		},
	})
	return srv.Serve(ctx)
}
