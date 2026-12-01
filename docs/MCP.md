# StrongDMM MCP Server

This fork of StrongDMM has a built-in [Model Context Protocol](https://modelcontextprotocol.io) server.
It lets AI agents (Claude Code, Claude Desktop, any MCP client) create, edit, validate,
visually inspect and save BYOND `.dmm` maps using StrongDMM's own map model, so the agent
gets the editor's parsing, prefab handling, undo/redo and minimal-diff saving.

The server is headless: it doesn't open a window and doesn't need a GPU. Maps are rendered
by a software renderer that follows the editor's rules for sprite placement, `dir`,
pixel offsets, `color`/`alpha`, and plane/layer ordering.

## Running

```
StrongDMM mcp [flags]
```

| Flag | Description |
| --- | --- |
| `-dme <path>` | Load this environment on start. |
| `-map <path>` | Open this map on start (repeatable). The `.dme` is found in parent folders if `-dme` is omitted. |
| `-http <addr>` | Serve streamable HTTP on `addr` (e.g. `127.0.0.1:8765`) instead of stdio. |
| `-data-dir <dir>` | Where logs and map backups go. Default: the StrongDMM internal dir (`%APPDATA%/StrongDMM` or `~/.strongdmm`). |

Logs go to `<data-dir>/logs/mcp *.log` (set `SDMM_MCP_LOG_STDERR=1` to also print them on stderr).
Stdout carries only the MCP protocol. Every opened map is backed up to `<data-dir>/backup/mcp/` first.

### Claude Code

```
claude mcp add strongdmm -- "C:/path/to/StrongDMM.exe" mcp
```

or in `.mcp.json`:

```json
{
  "mcpServers": {
    "strongdmm": {
      "command": "C:/path/to/StrongDMM.exe",
      "args": ["mcp", "-dme", "C:/path/to/codebase/codebase.dme"]
    }
  }
}
```

## Conventions

* Coordinates are BYOND's: 1-based `(x, y, z)`, `x` grows east and **`y` grows north** (`y = 1` is the south row).
  Images and text grids are drawn with north at the top.
* Regions are inclusive: `x..x2`, `y..y2`. Omitting all of `x/y/x2/y2` means the whole z-level.
* Var values are raw DM literals, as in a `.dmm`: `"Bar"` for strings, `'icons/x.dmi'` for files,
  `4` for numbers, `/obj/item` for types, `list(...)` for lists. `#define`s (e.g. `NORTH`) aren't available in maps.
* Placing a `/turf` or `/area` replaces the tile's turf/area; placing an `/obj` or `/mob` adds it on top.
* When exactly one map is open, the `map` argument can be omitted. Edits stay in memory until `save_map`.

## Tools

### Environment

| Tool | Purpose |
| --- | --- |
| `load_environment` | Parse a `.dme`. |
| `environment_info` | Root, type count, `world` turf/area/icon_size. |
| `list_maps` | `.dmm` files under the environment root. |
| `search_types` | Find types by path/name words, optionally under a base type. |
| `get_type` | Source location, parent, children, own or all vars, read-only vars. |
| `list_subtypes` | Subtype tree. |
| `preview_type` | Render a type (with optional vars) before placing it; all directions with `dirs`. |
| `icon_info` | States of a `.dmi` with dirs/frames, optional contact sheet. |

### Map lifecycle

| Tool | Purpose |
| --- | --- |
| `open_map` | Open a `.dmm` (auto-loads its environment). |
| `create_map` | New map filled with a turf and an area (TGM or DMM). |
| `list_open_maps`, `map_info` | Size, format, unsaved state, undo/redo, content bounds and most common types per z-level. |
| `map_changes` | Tiles changed since open/save, with before/after contents. |
| `save_map` | Validate, then save in place or to a new path; keeps the format and reuses keys for minimal diffs. |
| `close_map` | Close (refuses on unsaved changes unless `discard`). |

### Reading

| Tool | Purpose |
| --- | --- |
| `get_tile` | Every instance on a tile with index, edited vars and key effective vars. |
| `read_region` | Region as a keyed text grid with a legend (like a `.dmm` dictionary); filter by base type. |
| `find_instances` | Find a type (and subtypes) by region/z-level, optionally filtering by var values. |

### Editing (all undoable except `resize_map`)

| Tool | Purpose |
| --- | --- |
| `place` | Place instances on a tile/region; `shape: outline` for walls; `clear_objs`. |
| `paint` | Paint an ASCII template with a legend of character to instances. |
| `remove` | Remove a type (and subtypes) from a region, or one instance by index. |
| `set_tile` | Replace the full contents of tiles. |
| `edit_vars` | Set/unset vars on matching instances or one instance by index. |
| `replace_type` | Swap a type for another, optionally keeping valid edited vars. |
| `copy_region` | Copy/move a region within a map or from another open map, per base type. |
| `resize_map` | Change the map size. |
| `undo`, `redo` | Step through the edit history. |

### Visual inspection

| Tool | Purpose |
| --- | --- |
| `render_map` | PNG of a region or z-level. Filters: base `types`, `include_paths`/`exclude_paths`, `min_layer`/`max_layer`, `planes`. Extras: grid, coordinate labels, `area_overlay` (tint + borders + legend), `highlight_paths`, `highlight_tiles`, `highlight_changes`, `output_path`. |
| `list_layers` | The visual layers present in a region, grouped by type, plane or plane+layer, with counts. |
| `render_layers` | One labelled image per layer group, optionally `cumulative` to show the scene building up. |
| `render_tile` | Zoomed tile neighbourhood plus a strip of every instance on the tile drawn separately in stacking order. |

### Validation

`validate_map` reports, grouped with sample coordinates:

* **errors** (block `save_map`): unknown types (dropped on save), vars not defined on the type, const/static vars edited,
  invalid DM literals, unknown type paths in values, tiles without a turf or area, multiple areas, save/load round-trip mismatches;
* **warnings**: tmp vars edited, missing icon files/states set by the map, identical objects stacked on a tile, stacked turfs;
* **info** (lint): missing sprites inherited from the type, dense objects on dense turfs, several dense objects on a tile,
  built tiles left in the default area.

## Changes to the editor core

To run headless, a few core packages were adjusted, without changing editor behaviour:

* `dmicon`: OpenGL textures are created lazily on first use instead of when the icon is loaded.
* `dmmsave.SaveE` / `dmmdata.Save*`: return errors instead of only logging them or showing dialogs.
* `sdmmparser`: links `synchronization` on Windows, which newer Rust toolchains need.
