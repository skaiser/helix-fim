// Command helix-fim is a small language server that gives Helix (or any LSP client)
// fill-in-the-middle code completions from llama-server's /infill endpoint.
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"

	"gitlab.com/theinfinite3/helix-fim/internal/rpc"
	"gitlab.com/theinfinite3/helix-fim/internal/server"
)

func main() {
	showVersion := flag.Bool("version", false, "print the version and exit")
	logPath := flag.String("log", "", "append logs to this file instead of stderr")
	flag.Parse()

	if *showVersion {
		fmt.Println("helix-fim", server.Version)
		return
	}

	var logOutput io.Writer = os.Stderr
	if *logPath != "" {
		file, err := os.OpenFile(*logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			fmt.Fprintln(os.Stderr, "helix-fim:", err)
			os.Exit(1)
		}
		defer file.Close()
		logOutput = file
	}
	logger := log.New(logOutput, "helix-fim: ", log.LstdFlags)

	lsp := server.New(rpc.NewConn(os.Stdin, os.Stdout), logger, server.Options{})
	if err := lsp.Run(); err != nil {
		logger.Printf("stopped: %v", err)
		os.Exit(1)
	}
	if !lsp.ExitedCleanly() {
		os.Exit(1)
	}
}
