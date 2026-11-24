package render

import (
	"slices"
	"strings"
	"unicode"
)

// MaxListed borne le nombre de noms cités par liste dans un avertissement.
const MaxListed = 20

// NameList est une liste de noms distincts destinée à un avertissement :
// plafonnée à MaxListed noms (mémoire bornée), sans caractère non imprimable.
type NameList struct {
	names    []string
	overflow bool
}

// Add ajoute name s'il est nouveau ; ses runes non imprimables deviennent
// « ? ». Au-delà de MaxListed noms, Add ne retient plus que le dépassement.
func (l *NameList) Add(name string) {
	name = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, name)
	if slices.Contains(l.names, name) {
		return
	}
	if len(l.names) >= MaxListed {
		l.overflow = true
		return
	}
	l.names = append(l.names, name)
}

// Empty indique si la liste est vide.
func (l *NameList) Empty() bool { return len(l.names) == 0 }

// Overflow indique si des noms ont été écartés faute de place.
func (l *NameList) Overflow() bool { return l.overflow }

// Join renvoie les noms séparés par des virgules.
func (l *NameList) Join() string { return strings.Join(l.names, ", ") }

// NewWarning assemble les parties non vides (séparées par « ; ») en
// *Warning, suivi de « … » si overflow ; nil si aucune partie.
func NewWarning(overflow bool, parts ...string) error {
	parts = slices.DeleteFunc(slices.Clone(parts), func(s string) bool { return s == "" })
	if len(parts) == 0 {
		return nil
	}
	msg := strings.Join(parts, " ; ")
	if overflow {
		msg += " …"
	}
	return &Warning{Msg: msg}
}
