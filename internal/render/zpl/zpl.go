// Package zpl rend les étiquettes ZPL en PNG avec zebrash.
package zpl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/ingridhq/zebrash"
	"github.com/ingridhq/zebrash/drawers"

	"github.com/printpit/printpit/internal/render"
)

const (
	// maxInput plafonne la taille du document lu en mémoire pour l'aperçu.
	maxInput = 16 << 20
	// chunkSize : taille indicative des blocs analysés d'un coup.
	chunkSize = 1 << 20
	// maxSide et maxPixels bornent la surface d'une étiquette (cf. raster : 16 Mpx).
	maxSide   = 4000 * 8
	maxPixels = 16 << 20
	// rollHeightMM est la hauteur retenue pour un média en rouleau (HeightMM = 0).
	rollHeightMM = 150.0
	// defaultDpmm : 203 dpi si le profil n'indique aucune résolution.
	defaultDpmm = 8
)

// Renderer rend les documents ZPL, une page par étiquette (^XA…^XZ).
type Renderer struct{}

var _ render.Renderer = Renderer{}

// Render lit le document, l'analyse puis dessine chaque étiquette. ^PW du
// document l'emporte sur la largeur du média (géré par zebrash) ; ^PQ ne
// multiplie pas les aperçus. Une panique de zebrash est récupérée par la file.
func (Renderer) Render(ctx context.Context, in render.Input, out render.Emitter) error {
	rc, err := in.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxInput+1))
	if err != nil {
		return err
	}
	if len(data) > maxInput {
		return errors.New("document ZPL trop volumineux pour l'aperçu")
	}

	opts := drawerOptions(in)
	// Bornes de surface : Parse ne gère pas ^LL (hauteur = média) et ^PW ne fait
	// que réduire la largeur ; seul un média démesuré peut donc gonfler l'image.
	// Échec explicite et global : le profil est en cause, pas une étiquette.
	w, h := math.Ceil(opts.LabelWidthMm*float64(opts.Dpmm)), math.Ceil(opts.LabelHeightMm*float64(opts.Dpmm))
	if w > maxSide || h > maxSide || w*h > maxPixels {
		return fmt.Errorf("ZPL : étiquette de %.0f×%.0f points trop grande pour l'aperçu", w, h)
	}

	// Analyse par blocs d'au plus chunkSize octets coupés après un ^XZ : Parse
	// matérialise tout ce qu'il reçoit (≈ 30 fois la taille de l'entrée) et
	// l'arrêt au plafond de pages (ErrMaxPages) évite d'analyser le reste. Le
	// parseur est partagé entre les blocs : son état (~DG, ^CI…) persiste.
	parser, drawer := zebrash.NewParser(), zebrash.NewDrawer()
	page := 0
	for len(data) > 0 {
		chunk, rest := splitChunk(data)
		data = rest
		labels, err := parser.Parse(chunk)
		if err != nil {
			return fmt.Errorf("ZPL : %w", err)
		}
		for _, l := range labels {
			if err := ctx.Err(); err != nil {
				return err
			}
			page++
			var buf bytes.Buffer
			if err := drawer.DrawLabelAsPng(l, &buf, opts); err != nil {
				return fmt.Errorf("ZPL, étiquette %d : %w", page, err)
			}
			if err := out.PNG(&buf); err != nil {
				return err
			}
		}
	}
	if page == 0 {
		return errors.New("ZPL : aucune étiquette dans le document")
	}
	return nil
}

// splitChunk coupe data après le premier ^XZ situé au-delà de chunkSize octets
// (insensible à la casse, ou prend tout le reste).
func splitChunk(data []byte) (chunk, rest []byte) {
	if len(data) <= chunkSize {
		return data, nil
	}
	// zebrash compare les commandes sans tenir compte de la casse : « ^xz » aussi.
	for i := chunkSize; i+3 <= len(data); i++ {
		if data[i] == '^' && bytes.EqualFold(data[i+1:i+3], []byte("XZ")) {
			cut := i + 3
			return data[:cut], data[cut:]
		}
	}
	return data, nil
}

// drawerOptions déduit dimensions et densité du profil : média par défaut
// (ou premier média), rouleau = 150 mm de haut ; densité issue de la première
// résolution du profil (203 → 8 dpmm, 300 → 12, 600 → 24, sinon dpi/25,4).
func drawerOptions(in render.Input) drawers.DrawerOptions {
	p := in.Printer
	opts := drawers.DrawerOptions{Dpmm: defaultDpmm}
	if len(p.Resolutions) > 0 && p.Resolutions[0] > 0 {
		opts.Dpmm = int(math.Round(float64(p.Resolutions[0]) / 25.4))
	}
	for _, m := range p.Media {
		if m.Name == p.DefaultMedia || opts.LabelWidthMm == 0 {
			opts.LabelWidthMm, opts.LabelHeightMm = m.WidthMM, m.HeightMM
			if m.Name == p.DefaultMedia {
				break
			}
		}
	}
	if opts.LabelWidthMm > 0 && opts.LabelHeightMm == 0 {
		opts.LabelHeightMm = rollHeightMM
	}
	return opts
}
