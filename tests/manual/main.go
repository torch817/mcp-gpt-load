//go:build manual

// Command manual runs the local fake GPT Load API for hand-driven MCP demos.
//
//	go run -tags manual ./tests/manual
//
// It listens on 127.0.0.1:18999 by default (override with FAKEAPI_ADDR) and
// prints the bearer token it expects. It is a demo fixture, never a production
// server; it is excluded from normal builds by the "manual" tag.
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"

	"github.com/torch817/mcp-gpt-load/internal/fakeapi"
)

func main() {
	addr := os.Getenv("FAKEAPI_ADDR")
	if addr == "" {
		addr = "127.0.0.1:18999"
	}
	fixture := fakeapi.New().Seed()
	fixture.Close() // rebind the fixture handler to a fixed address

	srv := &http.Server{Handler: fixture.Handler()}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		os.Exit(1)
	}
	fmt.Printf("fake GPT Load API on http://%s\nAUTH_KEY=%s\n", addr, fixture.AuthKey)
	if err := srv.Serve(listener); err != nil {
		fmt.Fprintln(os.Stderr, "serve:", err)
		os.Exit(1)
	}
}
