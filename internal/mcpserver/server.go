// Package mcpserver implements a headless Model Context Protocol server for StrongDMM.
//
// The server exposes the StrongDMM map model (environment parsing, map loading, editing, undo/redo,
// saving) and a software renderer as MCP tools, so AI agents can create, edit, validate,
// visually inspect and save BYOND maps without the GUI.
//
// It is started with `StrongDMM mcp [flags]` and talks MCP over stdio by default.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"time"

	"sdmm/internal/env"
	"sdmm/internal/util"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// IsMcpCommand returns true when the program arguments request the MCP server mode.
func IsMcpCommand(args []string) bool {
	return len(args) > 1 && (args[1] == "mcp" || args[1] == "--mcp")
}

// Start runs the MCP server. args are the program arguments after the "mcp" sub-command.
// It returns the process exit code.
func Start(args []string) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	httpAddr := fs.String("http", "", "serve MCP over streamable HTTP on this address (e.g. 127.0.0.1:8765) instead of stdio")
	dmePath := fs.String("dme", "", "environment (.dme) to load on start")
	mapPaths := multiFlag{}
	fs.Var(&mapPaths, "map", "map (.dmm) to open on start (repeatable); the environment is detected automatically if -dme is omitted")
	internalDirFlag := fs.String("data-dir", "", "directory for logs and map backups (default: the StrongDMM internal dir)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	internalDir := *internalDirFlag
	if internalDir == "" {
		internalDir = defaultInternalDir()
	}
	_ = os.MkdirAll(internalDir, os.ModePerm)
	initLogs(internalDir)

	log.Info().Msgf("%s MCP server, %s", env.Title, env.Version)

	s := newServer(filepath.Join(internalDir, "backup", "mcp"))

	if *dmePath != "" {
		if _, err := s.st.loadEnvironment(*dmePath); err != nil {
			fmt.Fprintln(os.Stderr, "unable to load environment:", err)
			return 1
		}
	}
	for _, p := range mapPaths {
		if _, err := s.st.openMap(p); err != nil {
			fmt.Fprintln(os.Stderr, "unable to open map:", err)
			return 1
		}
	}

	ctx := context.Background()

	if *httpAddr != "" {
		handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.server }, nil)
		log.Info().Msgf("serving MCP over HTTP on %s", *httpAddr)
		fmt.Fprintf(os.Stderr, "StrongDMM MCP server listening on http://%s\n", *httpAddr)
		if err := http.ListenAndServe(*httpAddr, handler); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}

	log.Info().Msg("serving MCP over stdio")
	if err := s.server.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
		log.Print("mcp server stopped:", err)
		return 1
	}
	return 0
}

type multiFlag []string

func (m *multiFlag) String() string     { return fmt.Sprint(*m) }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func defaultInternalDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "strongdmm")
	}
	if runtime.GOOS == "windows" {
		return filepath.Join(home, "AppData", "Roaming", "StrongDMM")
	}
	return filepath.Join(home, ".strongdmm")
}

// initLogs configures logs to go to a file (and optionally stderr). Stdout is reserved for the MCP protocol.
func initLogs(internalDir string) {
	logDir := filepath.Join(internalDir, "logs")
	_ = os.MkdirAll(logDir, os.ModePerm)
	logFile := filepath.Join(logDir, "mcp "+time.Now().Format(util.TimeFormat)+".log")

	var writers []io.Writer
	if file, err := os.OpenFile(logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, os.ModePerm); err == nil {
		writers = append(writers, zerolog.ConsoleWriter{Out: file, TimeFormat: time.DateTime, NoColor: true})
	}
	if os.Getenv("SDMM_MCP_LOG_STDERR") != "" {
		writers = append(writers, zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: time.DateTime, NoColor: true})
	}
	if len(writers) == 0 {
		writers = append(writers, io.Discard)
	}
	log.Logger = zerolog.New(zerolog.MultiLevelWriter(writers...)).With().Timestamp().Logger()
}

// Server wraps the MCP server and the editing state.
type Server struct {
	mu     sync.Mutex
	st     *state
	server *mcp.Server
}

func newServer(backupDir string) *Server {
	s := &Server{st: newState(backupDir)}
	s.server = mcp.NewServer(&mcp.Implementation{
		Name:    "strongdmm",
		Title:   "StrongDMM",
		Version: env.Version,
	}, &mcp.ServerOptions{Instructions: serverInstructions})
	s.registerTools()
	return s
}

const serverInstructions = `StrongDMM MCP server: create, edit, validate, render and save BYOND .dmm maps.

Workflow: load_environment (the .dme of the codebase) or just open_map (the .dme is auto-detected from parent folders) -> inspect (map_info, read_region, get_tile, render_map, render_layers) -> edit (place, paint, remove, edit_vars, replace_type, copy_region, set_tile, resize_map; undo/redo available) -> validate_map -> save_map.

Coordinates follow BYOND: 1-based (x, y, z); x grows east, y grows NORTH (y=1 is the bottom/south row). Rendered images and text grids are drawn with north at the top. Regions are inclusive (x..x2, y..y2).

Var values are raw DM literals exactly as they appear in a .dmm: strings need double quotes ("Bar"), files single quotes ('icons/x.dmi'), numbers bare (4), types as paths (/obj/item), lists as list(...). Placing a /turf or /area replaces the tile's existing turf/area; placing an /obj or /mob adds it on top.

If only one map is open, the "map" argument can be omitted. Edits are kept in memory until save_map is called.`

func (s *Server) registerTools() {
	s.registerMapTools()
	s.registerEditTools()
	s.registerRenderTools()
	s.registerValidateTools()
}

type toolHandler[In any] func(in In) (*mcp.CallToolResult, error)

// addTool registers a tool whose handler runs under the global state lock and is protected from panics.
func addTool[In any](s *Server, name, title, desc string, readOnly bool, h toolHandler[In]) {
	tool := &mcp.Tool{
		Name:        name,
		Title:       title,
		Description: desc,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly},
	}
	mcp.AddTool(s.server, tool, func(_ context.Context, _ *mcp.CallToolRequest, in In) (res *mcp.CallToolResult, out any, err error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		defer func() {
			if r := recover(); r != nil {
				log.Error().Msgf("panic in tool [%s]: %v\n%s", name, r, debug.Stack())
				res, err = nil, fmt.Errorf("internal error in %s: %v", name, r)
			}
		}()
		start := time.Now()
		res, err = h(in)
		log.Printf("tool [%s] finished in [%d] ms (err: %v)", name, time.Since(start).Milliseconds(), err)
		return res, nil, err
	})
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func jsonResult(v any) (*mcp.CallToolResult, error) {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return nil, err
	}
	return textResult(string(b)), nil
}
