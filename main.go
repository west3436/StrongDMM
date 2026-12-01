package main

import (
	"os"

	"sdmm/internal/app"
	"sdmm/internal/mcpserver"
)

func main() {
	// `StrongDMM mcp [flags]` runs the headless MCP server instead of the editor.
	if mcpserver.IsMcpCommand(os.Args) {
		os.Exit(mcpserver.Start(os.Args[2:]))
	}

	app.Start()
	os.Exit(0)
}
