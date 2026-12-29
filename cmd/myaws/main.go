// Command myaws is the CLI of myaws: go run ./cmd/myaws s3 ls
package main

import (
	"context"
	"net/http"
	"os"
	"os/signal"

	"github.com/spf13/cobra"

	"myaws/internal/client"
	"myaws/internal/tui"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := newRoot().ExecuteContext(ctx)
	stop()
	if err != nil {
		os.Exit(1) // cobra has printed the error
	}
}

func newRoot() *cobra.Command {
	root := &cobra.Command{Use: "myaws", Short: "Use the myaws services through the gateway", SilenceUsage: true}
	endpoint := root.PersistentFlags().String("endpoint", "http://127.0.0.1:9001", "address of the gateway")
	cl := func() *client.Client { return client.New(*endpoint, http.DefaultClient) }
	ui := &cobra.Command{Use: "tui", Short: "Browse, upload, download and delete objects in a terminal UI", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return tui.Run(cmd.Context(), cl()) }}
	root.AddCommand(newS3(cl), ui)
	return root
}
