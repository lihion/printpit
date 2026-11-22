package printer_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/printpit/printpit/internal/printer"
	"github.com/stretchr/testify/require"
)

func writeYAML(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "printers.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestLoadYAMLPreset(t *testing.T) {
	path := writeYAML(t, `printers:
  - slug: z
    preset: zebra-zd421-203
    name: "Quai 3"
    raw: {port: 9101}
`)
	list, err := printer.LoadYAML(path)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, "z", list[0].Slug)
	require.Equal(t, "Zebra", list[0].Make)
	require.Equal(t, "Quai 3", list[0].Name)
	require.Equal(t, 9101, list[0].Raw.Port)
	require.True(t, list[0].Raw.Enabled)
}

func TestLoadYAMLErrors(t *testing.T) {
	path := writeYAML(t, "printers:\n  - slug: z\n    preset: inexistant\n")
	_, err := printer.LoadYAML(path)
	require.ErrorContains(t, err, "inexistant")

	path = writeYAML(t, "printers: [\n  - : :")
	_, err = printer.LoadYAML(path)
	require.ErrorContains(t, err, path)

	path = writeYAML(t, "printers:\n  - name: sans slug\n")
	_, err = printer.LoadYAML(path)
	require.ErrorContains(t, err, "slug")

	path = writeYAML(t, "printers:\n  - slug: a\n    champ_inconnu: 1\n")
	_, err = printer.LoadYAML(path)
	require.ErrorContains(t, err, "champ_inconnu")
}
