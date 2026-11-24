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

	labels, err := zebrash.NewParser().Parse(data)
	if err != nil {
		return fmt.Errorf("ZPL : %w", err)
	}
	if len(labels) == 0 {
		return errors.New("ZPL : aucune étiquette dans le document")
	}

	opts := drawerOptions(in)
	drawer := zebrash.NewDrawer()
	for i, l := range labels {
		if err := ctx.Err(); err != nil {
			return err
		}
		var buf bytes.Buffer
		if err := drawer.DrawLabelAsPng(l, &buf, opts); err != nil {
			return fmt.Errorf("ZPL, étiquette %d : %w", i+1, err)
		}
		if err := out.PNG(&buf); err != nil {
			return err
		}
	}
	return nil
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
