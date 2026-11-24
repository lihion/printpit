package raster

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/printpit/printpit/internal/render"
)

// Format Apple URF (« UNIRAST »), tel que décrit par libcupsfilters
// (urftopdf, en-têtes urf_file_header / urf_page_header) et écrit par CUPS
// (raster-stream.c, cups_raster_update) : synchronisation « UNIRAST\0 »,
// nombre de pages sur 32 bits big-endian (0 = inconnu, lecture jusqu'à la fin),
// puis pour chaque page un en-tête de 32 octets suivi des lignes compressées
// (même compression que PWG).
const (
	urfSync       = "UNIRAST\x00"
	urfHeaderSize = 32

	// Décalages dans l'en-tête de page URF.
	urfOffBitsPerPixel = 0  // octet : 8, 16, 24 ou 48
	urfOffColorSpace   = 1  // octet : voir urfCSpace*
	urfOffDuplex       = 2  // octet : 1 recto, 2 petit bord, 3 grand bord
	urfOffQuality      = 3  // octet : 3 brouillon, 4 normal, 5 haute
	urfOffWidth        = 12 // largeur en pixels
	urfOffHeight       = 16 // hauteur en lignes
	urfOffResolution   = 20 // résolution en dpi (identique en x et y)
)

// Espaces colorimétriques URF (cups_raster_update de CUPS).
const (
	urfCSpaceSGray = 0 // sGray
	urfCSpaceSRGB  = 1 // sRGB
	urfCSpaceW     = 4 // niveaux de gris (appareil)
	urfCSpaceRGB   = 5 // RGB (appareil)
)

// URF rend les flux Apple URF.
type URF struct{}

var _ render.Renderer = URF{}

// Render décode et émet chaque page du flux.
func (URF) Render(ctx context.Context, in render.Input, out render.Emitter) error {
	rc, err := in.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	r := bufio.NewReaderSize(rc, 64<<10)

	file := make([]byte, len(urfSync)+4)
	if _, err := io.ReadFull(r, file); err != nil || string(file[:len(urfSync)]) != urfSync {
		return errors.New("URF : synchronisation « UNIRAST » absente")
	}
	count := binary.BigEndian.Uint32(file[len(urfSync):])
	header := make([]byte, urfHeaderSize)
	for page := 1; count == 0 || uint32(page) <= count; page++ {
		n, err := io.ReadFull(r, header)
		if n == 0 && errors.Is(err, io.EOF) {
			switch {
			case count > 0:
				return fmt.Errorf("URF : page %d annoncée (sur %d) mais flux terminé", page, count)
			case page == 1:
				return errors.New("URF : aucune page dans le flux")
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("URF, page %d : en-tête de page tronqué", page)
		}
		f, err := parseURFHeader(header)
		if err != nil {
			return fmt.Errorf("URF, page %d : %w", page, err)
		}
		img, err := decodePage(ctx, r, f, in.DPI)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("URF, page %d : %w", page, err)
		}
		if err := out.Image(img); err != nil {
			return err
		}
	}
	return nil
}

// parseURFHeader lit et vérifie un en-tête de page URF.
func parseURFHeader(h []byte) (pageFormat, error) {
	dim := func(off int) int { return clampDim(binary.BigEndian.Uint32(h[off:])) }
	res := dim(urfOffResolution)
	f := pageFormat{
		width:        dim(urfOffWidth),
		height:       dim(urfOffHeight),
		xres:         res,
		yres:         res,
		bitsPerPixel: int(h[urfOffBitsPerPixel]),
	}
	if err := f.checkDimensions(); err != nil {
		return f, err
	}
	cs := h[urfOffColorSpace]
	switch {
	case (cs == urfCSpaceSGray || cs == urfCSpaceW) && (f.bitsPerPixel == 8 || f.bitsPerPixel == 16):
		f.model = modelGray
	case (cs == urfCSpaceSRGB || cs == urfCSpaceRGB) && (f.bitsPerPixel == 24 || f.bitsPerPixel == 48):
		f.model = modelRGB
	default:
		return f, errUnsupported(uint32(cs), uint32(f.bitsPerPixel))
	}
	return f, nil
}
