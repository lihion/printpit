package printer

import (
	"bytes"
	"encoding/json"
	"errors"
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

// ErrUnknownPreset signale un `preset` qui n'existe pas.
var ErrUnknownPreset = errors.New("preset inconnu")

// FromPreset construit une imprimante à partir d'une entrée libre (clés = noms JSON) :
// si la clé `preset` est présente, le modèle prédéfini sert de base, puis les autres
// clés le surchargent. Les clés inconnues sont refusées. L'entrée n'est pas modifiée.
func FromPreset(entry map[string]any) (Printer, error) {
	var p Printer
	fields := make(map[string]any, len(entry))
	for k, v := range entry {
		fields[k] = v
	}
	if id, ok := fields["preset"]; ok {
		name, _ := id.(string)
		found := false
		for _, pr := range Presets() {
			if pr.ID == name {
				p, found = pr.Printer, true
				break
			}
		}
		if !found {
			return Printer{}, fmt.Errorf("%w %q", ErrUnknownPreset, fmt.Sprint(id))
		}
		delete(fields, "preset")
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return Printer{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Printer{}, err
	}
	return p, nil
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
	out := make([]Printer, 0, len(doc.Printers))
	for i, entry := range doc.Printers {
		p, err := FromPreset(entry)
		if err != nil {
			return nil, fmt.Errorf("%s : printers[%d] : %w", path, i, err)
		}
		if p.Slug == "" {
			return nil, fmt.Errorf("%s : printers[%d] : slug obligatoire", path, i)
		}
		out = append(out, p)
	}
	return out, nil
}
