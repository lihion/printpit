package printer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"iter"
	"os"

	"gopkg.in/yaml.v3"
)

func mapsKeys[V any](m map[string]V) iter.Seq[string] {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// LoadYAML lit un fichier « printers: [...] ». Chaque entrée peut référencer
// un `preset: <id>` puis surcharger des champs (mêmes noms que le JSON) ; `slug` est obligatoire.
func LoadYAML(path string) ([]Printer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("lecture de %s : %w", path, err)
	}
	var doc struct {
		Printers []map[string]any `yaml:"printers"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("YAML invalide (%s) : %w", path, err)
	}
	presets := make(map[string]Printer)
	for _, pr := range Presets() {
		presets[pr.ID] = pr.Printer
	}

	out := make([]Printer, 0, len(doc.Printers))
	for i, entry := range doc.Printers {
		var p Printer
		if id, ok := entry["preset"]; ok {
			name, _ := id.(string)
			base, found := presets[name]
			if !found {
				return nil, fmt.Errorf("%s : printers[%d] : preset inconnu %q", path, i, fmt.Sprint(id))
			}
			p = base
			delete(entry, "preset")
		}
		raw, err := json.Marshal(entry)
		if err != nil {
			return nil, fmt.Errorf("%s : printers[%d] : %w", path, i, err)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			return nil, fmt.Errorf("%s : printers[%d] : %w", path, i, err)
		}
		if p.Slug == "" {
			return nil, fmt.Errorf("%s : printers[%d] : slug obligatoire", path, i)
		}
		out = append(out, p)
	}
	return out, nil
}

