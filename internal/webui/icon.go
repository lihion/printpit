package webui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strconv"
	"sync"
)

// IconPath est le chemin de l'icône d'imprimante annoncée en IPP (printer-icons).
const IconPath = "/icons/printer-128.png"

const iconSize = 128

var (
	iconOnce sync.Once
	iconPNG  []byte
)

// printerIcon dessine (une seule fois) une imprimante stylisée 128×128 sur fond
// transparent : feuille en attente, corps, fente de sortie et voyant.
func printerIcon() []byte {
	iconOnce.Do(func() {
		img := image.NewNRGBA(image.Rect(0, 0, iconSize, iconSize))
		fill := func(x0, y0, x1, y1 int, c color.NRGBA) {
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					img.SetNRGBA(x, y, c)
				}
			}
		}
		paper := color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
		edge := color.NRGBA{R: 0x9c, G: 0xa3, B: 0xaf, A: 0xff}
		body := color.NRGBA{R: 0x33, G: 0x41, B: 0x55, A: 0xff}
		slot := color.NRGBA{R: 0x11, G: 0x18, B: 0x27, A: 0xff}
		led := color.NRGBA{R: 0x22, G: 0xc5, B: 0x5e, A: 0xff}

		fill(32, 12, 96, 52, edge) // feuille en attente (bordure)
		fill(34, 14, 94, 52, paper)
		fill(12, 48, 116, 100, body) // corps
		fill(28, 84, 100, 90, slot)  // fente de sortie
		fill(32, 88, 96, 120, edge)  // feuille imprimée (bordure)
		fill(34, 88, 94, 118, paper)
		for y := 96; y < 114; y += 6 { // lignes de texte
			fill(40, y, 88, y+2, edge)
		}
		fill(96, 58, 106, 66, led) // voyant

		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			panic(err) // encodage en mémoire d'une image valide
		}
		iconPNG = buf.Bytes()
	})
	return iconPNG
}

func serveIcon(w http.ResponseWriter, _ *http.Request) {
	data := printerIcon()
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(data)
}
