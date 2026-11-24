package render

import "github.com/printpit/printpit/internal/printer"

const (
	// MaxInput plafonne la taille d'un document lu en mémoire pour l'aperçu
	// par les moteurs d'étiquettes.
	MaxInput = 16 << 20
	// MaxLabelSide et MaxLabelPixels bornent la surface d'une étiquette rendue.
	MaxLabelSide   = 4000 * 8
	MaxLabelPixels = 16 << 20
	// RollHeightMM est la hauteur retenue pour un média en rouleau (HeightMM = 0).
	RollHeightMM = 150.0
	// DefaultDPI est la résolution retenue si le profil n'en indique aucune.
	DefaultDPI = 203
)

// LabelDPI renvoie la première résolution du profil, ou DefaultDPI.
func LabelDPI(p printer.Printer) int {
	if len(p.Resolutions) > 0 && p.Resolutions[0] > 0 {
		return p.Resolutions[0]
	}
	return DefaultDPI
}

// LabelMedia renvoie les dimensions (mm) du média par défaut du profil, ou du
// premier média à défaut ; un média en rouleau reçoit RollHeightMM. Les deux
// valeurs sont nulles si le profil n'a aucun média.
func LabelMedia(p printer.Printer) (widthMM, heightMM float64) {
	for _, m := range p.Media {
		if m.Name == p.DefaultMedia || widthMM == 0 {
			widthMM, heightMM = m.WidthMM, m.HeightMM
			if m.Name == p.DefaultMedia {
				break
			}
		}
	}
	if widthMM > 0 && heightMM == 0 {
		heightMM = RollHeightMM
	}
	return widthMM, heightMM
}

// LabelTooLarge indique si une étiquette de w×h points dépasse les plafonds
// de surface.
func LabelTooLarge(w, h float64) bool {
	return w > MaxLabelSide || h > MaxLabelSide || w*h > MaxLabelPixels
}
