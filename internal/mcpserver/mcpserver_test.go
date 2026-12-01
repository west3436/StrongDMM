package mcpserver

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sdmm/internal/dmapi/dmmap"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckValue(t *testing.T) {
	st := newState(t.TempDir())
	valid := []string{`null`, `1`, `-4.5`, `1e3`, `"text"`, `"esc \" quote"`, `'icons/a.dmi'`, `list("a" = 1, "b")`, `{"multi"}`, `/obj/x`}
	for _, v := range valid {
		assert.Empty(t, st.checkValue(v), v)
	}
	invalid := []string{``, `text`, `NORTH`, `"unterminated`, `"bad"quote"`, `list("a"`, `'file`}
	for _, v := range invalid {
		assert.NotEmpty(t, st.checkValue(v), v)
	}
}

func TestRegionArgs(t *testing.T) {
	for _, tc := range []struct {
		in   RegionArgs
		want Region
	}{
		{RegionArgs{}, Region{1, 1, 10, 8, 1}},
		{RegionArgs{X: 3, Y: 4}, Region{3, 4, 3, 4, 1}},
		{RegionArgs{X: 5, Y: 6, X2: 2, Y2: 1, Z: 2}, Region{2, 1, 5, 6, 2}},
	} {
		r, err := tc.in.region(newTestDmm(10, 8, 2))
		require.NoError(t, err)
		assert.Equal(t, tc.want, r)
	}
	_, err := RegionArgs{X: 11, Y: 1}.region(newTestDmm(10, 8, 2))
	assert.Error(t, err)
	_, err = RegionArgs{Z: 3}.region(newTestDmm(10, 8, 2))
	assert.Error(t, err)
}

func TestLabelStep(t *testing.T) {
	assert.Equal(t, 1, labelStep(32))
	assert.Equal(t, 5, labelStep(8))
	assert.Equal(t, 100, labelStep(0.1))
}

// TestEndToEnd drives the server through the MCP protocol with a tiny generated environment.
func TestEndToEnd(t *testing.T) {
	root := t.TempDir()
	writeFixtureEnv(t, root)

	s := newServer(filepath.Join(root, "backup"))
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	_, err := s.server.Connect(ctx, st, nil)
	require.NoError(t, err)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	require.NoError(t, err)
	defer cs.Close()

	call := func(name string, args map[string]any) (*mcp.CallToolResult, string) {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		require.NoError(t, err, name)
		var sb strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				sb.WriteString(tc.Text)
			}
		}
		return res, sb.String()
	}
	ok := func(name string, args map[string]any) (*mcp.CallToolResult, string) {
		t.Helper()
		res, text := call(name, args)
		require.False(t, res.IsError, "%s failed: %s", name, text)
		return res, text
	}
	fails := func(name string, args map[string]any, contains string) {
		t.Helper()
		res, text := call(name, args)
		require.True(t, res.IsError, "%s should fail", name)
		assert.Contains(t, text, contains)
	}

	ok("load_environment", map[string]any{"path": filepath.Join(root, "test.dme")})
	mapPath := filepath.Join(root, "maps", "test.dmm")
	ok("create_map", map[string]any{"path": mapPath, "width": 6, "height": 5, "turf": map[string]any{"path": "/turf/floor"}})

	// Paint a 3x3 room with walls in the corners and a table in the middle.
	_, text := ok("paint", map[string]any{"x": 2, "y": 4, "rows": []string{"W.W", ".T.", "W.W"}, "legend": map[string]any{
		"W": []any{map[string]any{"path": "/turf/wall"}},
		"T": []any{map[string]any{"path": "/obj/table"}, map[string]any{"path": "/area/room"}},
	}})
	assert.Contains(t, text, "5 tile(s) changed")

	fails("place", map[string]any{"x": 1, "y": 1, "instances": []any{map[string]any{"path": "/obj/table", "vars": map[string]any{"material": "wood"}}}}, "not a valid DM literal")
	fails("place", map[string]any{"x": 1, "y": 1, "instances": []any{map[string]any{"path": "/obj/table", "vars": map[string]any{"fixed": "2"}}}}, "const")
	fails("place", map[string]any{"x": 1, "y": 1, "instances": []any{map[string]any{"path": "/obj/tabel"}}}, "did you mean")

	ok("edit_vars", map[string]any{"x": 3, "y": 3, "path": "/obj/table", "set": map[string]any{"dir": "4"}})

	_, text = ok("read_region", map[string]any{"x": 2, "y": 2, "x2": 4, "y2": 4})
	assert.Contains(t, text, "/obj/table{dir = 4}")

	// The table faces east: the east sprite of the fixture icon is blue.
	res, _ := ok("render_map", map[string]any{"x": 3, "y": 3, "scale": 1, "grid": false, "labels": false})
	img := decodeImage(t, res)
	assert.Equal(t, color.RGBA{0, 0, 255, 255}, toRGBA(img.At(16, 16)))

	// Only turfs: the table disappears, the floor is grey.
	res, _ = ok("render_map", map[string]any{"x": 3, "y": 3, "scale": 1, "grid": false, "labels": false, "types": []string{"turf"}})
	assert.Equal(t, color.RGBA{128, 128, 128, 255}, toRGBA(decodeImage(t, res).At(16, 16)))

	res, text = ok("render_layers", map[string]any{"group_by": "type"})
	assert.Contains(t, text, "Panel 1: turf")
	assert.GreaterOrEqual(t, len(res.Content), 4)

	_, text = ok("render_tile", map[string]any{"x": 3, "y": 3})
	assert.Contains(t, text, "/obj/table{dir = 4}")

	_, text = ok("validate_map", map[string]any{})
	assert.Contains(t, text, "OK: no errors")

	ok("undo", map[string]any{})
	_, text = ok("get_tile", map[string]any{"x": 3, "y": 3})
	assert.NotContains(t, text, "edited_vars")
	ok("redo", map[string]any{})

	_, text = ok("save_map", map[string]any{})
	assert.Contains(t, text, "Saved")
	data, err := os.ReadFile(mapPath)
	require.NoError(t, err)
	assert.Contains(t, string(data), "/obj/table{\n\tdir = 4\n\t}")
	assert.Contains(t, string(data), "/area/room")

	// Reopen from disk and compare.
	ok("close_map", map[string]any{})
	ok("open_map", map[string]any{"path": mapPath})
	_, text = ok("find_instances", map[string]any{"path": "/obj/table"})
	assert.Contains(t, text, "(3,3,1)")

	// Removing a turf restores world.turf.
	ok("remove", map[string]any{"x": 2, "y": 4, "path": "/turf/wall"})
	_, text = ok("get_tile", map[string]any{"x": 2, "y": 4})
	assert.Contains(t, text, "/turf/space")

	fails("close_map", map[string]any{}, "unsaved changes")
	ok("close_map", map[string]any{"discard": true})
}

func newTestDmm(x, y, z int) *dmmap.Dmm {
	return &dmmap.Dmm{MaxX: x, MaxY: y, MaxZ: z}
}

func decodeImage(t *testing.T, res *mcp.CallToolResult) image.Image {
	t.Helper()
	for _, c := range res.Content {
		if ic, ok := c.(*mcp.ImageContent); ok {
			img, err := png.Decode(bytes.NewReader(ic.Data))
			require.NoError(t, err)
			return img
		}
	}
	t.Fatal("no image in the result")
	return nil
}

func toRGBA(c color.Color) color.RGBA {
	r, g, b, a := c.RGBA()
	return color.RGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), uint8(a >> 8)}
}

const fixtureCode = `/world
	turf = /turf/space
	area = /area/space
	icon_size = 32

/area/space
/area/room
	name = "Room"

/turf
	icon = 'icons/test.dmi'
/turf/space
	icon_state = "space"
/turf/floor
	icon_state = "floor"
/turf/wall
	icon_state = "wall"
	density = 1
	opacity = 1

/obj/table
	icon = 'icons/test.dmi'
	icon_state = "table"
	density = 1
	var/material = "steel"
	var/const/fixed = 1
`

func writeFixtureEnv(t *testing.T, root string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(root, "test.dme"), []byte("// BEGIN_INCLUDE\n#include \"code.dm\"\n// END_INCLUDE\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "code.dm"), []byte(fixtureCode), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "icons"), 0o755))

	// States in order: space, floor, wall, table (4 dirs: S, N, E, W).
	colors := []color.RGBA{
		{0, 0, 0, 255}, {128, 128, 128, 255}, {60, 60, 60, 255},
		{255, 0, 0, 255}, {0, 255, 0, 255}, {0, 0, 255, 255}, {255, 255, 0, 255},
	}
	img := image.NewNRGBA(image.Rect(0, 0, 32*len(colors), 32))
	for i, c := range colors {
		for y := 0; y < 32; y++ {
			for x := 0; x < 32; x++ {
				img.Set(i*32+x, y, c)
			}
		}
	}
	desc := "# BEGIN DMI\nversion = 4.0\n\twidth = 32\n\theight = 32\n" +
		"state = \"space\"\n\tdirs = 1\n\tframes = 1\n" +
		"state = \"floor\"\n\tdirs = 1\n\tframes = 1\n" +
		"state = \"wall\"\n\tdirs = 1\n\tframes = 1\n" +
		"state = \"table\"\n\tdirs = 4\n\tframes = 1\n" +
		"# END DMI\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, "icons", "test.dmi"), pngWithZtxt(t, img, "Description", desc), 0o644))
}

// pngWithZtxt encodes the image and inserts a zTXt chunk right after IHDR, like BYOND does for DMI metadata.
func pngWithZtxt(t *testing.T, img image.Image, key, text string) []byte {
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	raw := buf.Bytes()

	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	_, _ = zw.Write([]byte(text))
	require.NoError(t, zw.Close())

	data := append(append([]byte(key), 0, 0), z.Bytes()...)
	chunk := make([]byte, 0, len(data)+12)
	chunk = binary.BigEndian.AppendUint32(chunk, uint32(len(data)))
	typed := append([]byte("zTXt"), data...)
	chunk = append(chunk, typed...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(typed))

	const ihdrEnd = 8 + 4 + 4 + 13 + 4 // signature + IHDR chunk
	out := append([]byte{}, raw[:ihdrEnd]...)
	out = append(out, chunk...)
	return append(out, raw[ihdrEnd:]...)
}
