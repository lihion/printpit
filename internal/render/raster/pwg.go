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

// Format PWG Raster (PWG 5102.4-2012, § 4.3) : synchronisation « RaS2 », puis
// pour chaque page un en-tête de 1796 octets (entiers non signés 32 bits
// big-endian) suivi des lignes compressées.
const (
	pwgSync       = "RaS2"
	pwgHeaderSize = 1796

	// Décalages dans l'en-tête de page (PWG 5102.4, tableau 3).
	pwgOffHWResolution = 276 // HWResolution[2] : résolution x, y en dpi
	pwgOffWidth        = 372 // Width : largeur en pixels
	pwgOffHeight       = 376 // Height : hauteur en lignes
	pwgOffBitsPerColor = 384 // BitsPerColor
	pwgOffBitsPerPixel = 388 // BitsPerPixel
	pwgOffBytesPerLine = 392 // BytesPerLine
	pwgOffColorOrder   = 396 // ColorOrder : 0 = entrelacé (chunky)
	pwgOffColorSpace   = 400 // ColorSpace (valeurs cups_cspace_t)
)

// Espaces colorimétriques PWG (PWG 5102.4 § 4.3.1.16, valeurs de CUPS).
const (
	pwgCSpaceW     = 0  // niveaux de gris (CUPS)
	pwgCSpaceRGB   = 1  // RGB
	pwgCSpaceK     = 3  // noir
	pwgCSpaceSGray = 18 // sGray
	pwgCSpaceSRGB  = 19 // sRGB
)

// PWG rend les flux PWG Raster.
type PWG struct{}

var _ render.Renderer = PWG{}

// Render décode et émet chaque page du flux.
func (PWG) Render(ctx context.Context, in render.Input, out render.Emitter) error {
	rc, err := in.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	r := bufio.NewReaderSize(rc, 64<<10)

	sync := make([]byte, len(pwgSync))
	if _, err := io.ReadFull(r, sync); err != nil || string(sync) != pwgSync {
		return errors.New("PWG : synchronisation « RaS2 » absente")
	}
	header := make([]byte, pwgHeaderSize)
	for page := 1; ; page++ {
		n, err := io.ReadFull(r, header)
		if n == 0 && errors.Is(err, io.EOF) {
			if page == 1 {
				return errors.New("PWG : aucune page dans le flux")
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("PWG, page %d : en-tête de page tronqué", page)
		}
		f, err := parsePWGHeader(header)
		if err != nil {
			return fmt.Errorf("PWG, page %d : %w", page, err)
		}
		img, err := decodePage(ctx, r, f, in.DPI)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("PWG, page %d : %w", page, err)
		}
		if err := out.Image(img); err != nil {
			return err
		}
	}
}

// parsePWGHeader lit et vérifie un en-tête de page PWG.
func parsePWGHeader(h []byte) (pageFormat, error) {
	u32 := func(off int) uint32 { return binary.BigEndian.Uint32(h[off:]) }
	dim := func(off int) int { return clampDim(u32(off)) }
	f := pageFormat{
		width:        dim(pwgOffWidth),
		height:       dim(pwgOffHeight),
		xres:         dim(pwgOffHWResolution),
		yres:         dim(pwgOffHWResolution + 4),
		bitsPerPixel: dim(pwgOffBitsPerPixel),
	}
	if err := f.checkDimensions(); err != nil {
		return f, err
	}
	cs := u32(pwgOffColorSpace)
	if u32(pwgOffColorOrder) != 0 {
		return f, fmt.Errorf("ordre des couleurs non pris en charge : %d", u32(pwgOffColorOrder))
	}
	switch {
	case (cs == pwgCSpaceW || cs == pwgCSpaceSGray) && (f.bitsPerPixel == 8 || f.bitsPerPixel == 16):
		f.model = modelGray
	case (cs == pwgCSpaceRGB || cs == pwgCSpaceSRGB) && (f.bitsPerPixel == 24 || f.bitsPerPixel == 48):
		f.model = modelRGB
	case cs == pwgCSpaceK && (f.bitsPerPixel == 1 || f.bitsPerPixel == 8 || f.bitsPerPixel == 16):
		f.model = modelBlack
	default:
		return f, errUnsupported(cs, u32(pwgOffBitsPerPixel))
	}
	if bpl := u32(pwgOffBytesPerLine); bpl != uint32(f.bytesPerLine()) {
		return f, fmt.Errorf("octets par ligne incohérents : %d annoncés, %d attendus (%d px × %d bits)",
			bpl, f.bytesPerLine(), f.width, f.bitsPerPixel)
	}
	return f, nil
}
