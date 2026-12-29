// Command myaws is the CLI of myaws: go run ./cmd/myaws s3 ls
package main

import (
	"context"
	"net/http"
	"os"
	"os/signal"

	"github.com/spf13/cobra"

	"myaws/internal/client"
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
	root.AddCommand(newS3(func() *client.Client { return client.New(*endpoint, http.DefaultClient) }))
	return root
}
