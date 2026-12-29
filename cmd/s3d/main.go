// Command s3d serves the S3 API: go run ./cmd/s3d -addr 127.0.0.1:9001
package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"myaws/internal/s3"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:9001", "listen address")
	flag.Parse()
	srv := &http.Server{
		Addr:              *addr,
		Handler:           s3.New(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	fmt.Fprintln(os.Stderr, "s3d:", srv.ListenAndServe())
	os.Exit(1)
}
