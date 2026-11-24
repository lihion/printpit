// Package raster rend les flux PWG Raster (PWG 5102.4) et Apple URF
// (« UNIRAST ») : décompression ligne par ligne et réduction à la résolution
// des aperçus pendant le décodage, sans jamais garder une page entière en
// pleine résolution en mémoire.
package raster

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
)

// maxDimension borne la largeur et la hauteur annoncées d'une page.
const maxDimension = 100000

// maxOutputPixels borne la taille d'un aperçu (64 Mo en RGBA) : un en-tête
// énorme à basse résolution est réduit davantage que le seul facteur DPI.
const maxOutputPixels = 1 << 24

// colorModel est la famille de couleurs d'une page.
type colorModel int

const (
	modelGray  colorModel = iota // niveaux de gris, 0 = noir
	modelRGB                     // rouge, vert, bleu
	modelBlack                   // noir (K), 0 = blanc
)

// pageFormat décrit une page raster, quel que soit le format d'origine.
type pageFormat struct {
	width, height int
	xres, yres    int // points par pouce
	bitsPerPixel  int // 1, 8, 16, 24 ou 48
	model         colorModel
}

// channels renvoie le nombre de canaux de la page.
func (f pageFormat) channels() int {
	if f.model == modelRGB {
		return 3
	}
	return 1
}

// bytesPerLine renvoie la taille d'une ligne décompressée.
func (f pageFormat) bytesPerLine() int {
	return (f.width*f.bitsPerPixel + 7) / 8
}

// unit renvoie la taille en octets d'un « pixel » de compression : CUPS
// (raster-stream.c) compresse par octet en dessous de 8 bits par pixel.
func (f pageFormat) unit() int {
	if f.bitsPerPixel < 8 {
		return 1
	}
	return f.bitsPerPixel / 8
}

// fillByte renvoie l'octet de blanc utilisé par le paquet 128.
func (f pageFormat) fillByte() byte {
	if f.model == modelBlack {
		return 0x00
	}
	return 0xff
}

// clampDim convertit une valeur d'en-tête ; au-delà de maxDimension elle reste
// invalide sans risque de débordement d'int.
func clampDim(v uint32) int {
	if v > maxDimension {
		return maxDimension + 1
	}
	return int(v)
}

// checkDimensions vérifie dimensions et résolution annoncées.
func (f pageFormat) checkDimensions() error {
	if f.width <= 0 || f.height <= 0 || f.width > maxDimension || f.height > maxDimension {
		return fmt.Errorf("dimensions de page invalides : %d × %d", f.width, f.height)
	}
	if f.xres <= 0 || f.yres <= 0 {
		return fmt.Errorf("résolution invalide : %d × %d dpi", f.xres, f.yres)
	}
	return nil
}

// errUnsupported signale une combinaison espace colorimétrique / profondeur
// non prise en charge.
func errUnsupported(colorSpace, bitsPerPixel uint32) error {
	return fmt.Errorf("espace colorimétrique non pris en charge : %d (%d bits par pixel)", colorSpace, bitsPerPixel)
}

// decodePage décompresse une page et la réduit à dpi au plus.
//
// Compression commune à PWG 5102.4 (§ 4.3.5) et à URF (libcupsfilters,
// urftopdf / raster-stream.c de CUPS) : pour chaque groupe de lignes, un
// octet n de répétition (la ligne vaut pour n+1 lignes), puis des paquets
// jusqu'à remplir la ligne : octet de contrôle 0–127 = le pixel suivant
// répété n+1 fois ; 129–255 = 257−n pixels littéraux ; 128 = fin de ligne
// remplie de blanc.
func decodePage(ctx context.Context, r *bufio.Reader, f pageFormat, dpi int) (image.Image, error) {
	s := newScaler(f, dpi)
	n := f.bytesPerLine()
	unit := f.unit()
	line := make([]byte, n)
	for y := 0; y < f.height; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rep, err := r.ReadByte()
		if err != nil {
			return nil, truncated(err)
		}
		count := int(rep) + 1
		if y+count > f.height {
			return nil, fmt.Errorf("répétition de ligne au-delà de la hauteur (ligne %d)", y)
		}
		if err := readLine(r, line, unit, f.fillByte()); err != nil {
			return nil, fmt.Errorf("ligne %d : %w", y, err)
		}
		for i := 0; i < count; i++ {
			s.addLine(line)
		}
		y += count
	}
	return s.finish(), nil
}

// readLine décompresse une ligne dans line.
func readLine(r *bufio.Reader, line []byte, unit int, fill byte) error {
	for pos := 0; pos < len(line); {
		ctrl, err := r.ReadByte()
		if err != nil {
			return truncated(err)
		}
		switch {
		case ctrl == 128:
			for i := pos; i < len(line); i++ {
				line[i] = fill
			}
			pos = len(line)
		case ctrl < 128:
			size := (int(ctrl) + 1) * unit
			if pos+size > len(line) {
				return errors.New("paquet de répétition qui déborde de la ligne")
			}
			if _, err := io.ReadFull(r, line[pos:pos+unit]); err != nil {
				return truncated(err)
			}
			for i := pos + unit; i < pos+size; i += unit {
				copy(line[i:i+unit], line[pos:pos+unit])
			}
			pos += size
		default:
			size := (257 - int(ctrl)) * unit
			if pos+size > len(line) {
				return errors.New("paquet littéral qui déborde de la ligne")
			}
			if _, err := io.ReadFull(r, line[pos:pos+size]); err != nil {
				return truncated(err)
			}
			pos += size
		}
	}
	return nil
}

// truncated traduit une fin de flux prématurée.
func truncated(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("données de page tronquées")
	}
	return err
}

// scaler réduit la page par moyenne de blocs fx × fy pendant le décodage :
// seule une ligne de sortie est en cours d'accumulation, et seule l'image
// réduite est gardée en mémoire.
type scaler struct {
	f        pageFormat
	fx, fy   int
	outW     int
	channels int
	sums     []uint64 // somme par pixel de sortie et par canal
	rows     int      // lignes accumulées dans la ligne de sortie courante
	oy       int      // ligne de sortie courante
	gray     *image.Gray
	rgba     *image.RGBA
}

// factor renvoie le facteur entier ceil(res / dpi), au moins 1.
func factor(res, dpi int) int {
	if dpi <= 0 || res <= dpi {
		return 1
	}
	return (res + dpi - 1) / dpi
}

func newScaler(f pageFormat, dpi int) *scaler {
	fx, fy := factor(f.xres, dpi), factor(f.yres, dpi)
	var outW, outH int
	// Multiplicateur commun aux deux axes (proportions gardées) jusqu'à
	// tenir dans maxOutputPixels.
	for k := 1; ; k++ {
		outW = (f.width + fx*k - 1) / (fx * k)
		outH = (f.height + fy*k - 1) / (fy * k)
		if outW*outH <= maxOutputPixels {
			fx, fy = fx*k, fy*k
			break
		}
	}
	s := &scaler{
		f:        f,
		fx:       fx,
		fy:       fy,
		outW:     outW,
		channels: f.channels(),
	}
	s.sums = make([]uint64, s.outW*s.channels)
	rect := image.Rect(0, 0, s.outW, outH)
	if s.channels == 3 {
		s.rgba = image.NewRGBA(rect)
	} else {
		s.gray = image.NewGray(rect)
	}
	return s
}

// addLine ajoute une ligne décompressée à l'accumulation.
func (s *scaler) addLine(line []byte) {
	f := s.f
	switch {
	case f.model == modelRGB:
		step := f.bitsPerPixel / 8 // 3 (8 bits) ou 6 (16 bits : octet fort seul)
		cs := step / 3
		for x := 0; x < f.width; x++ {
			o := (x / s.fx) * 3
			p := x * step
			s.sums[o] += uint64(line[p])
			s.sums[o+1] += uint64(line[p+cs])
			s.sums[o+2] += uint64(line[p+2*cs])
		}
	case f.bitsPerPixel == 1: // noir 1 bit : bit à 1 = noir
		for x := 0; x < f.width; x++ {
			if line[x>>3]&(0x80>>(x&7)) == 0 {
				s.sums[x/s.fx] += 255
			}
		}
	default: // niveaux de gris ou noir sur 8 ou 16 bits
		step := f.bitsPerPixel / 8
		for x := 0; x < f.width; x++ {
			v := line[x*step]
			if f.model == modelBlack {
				v = 255 - v
			}
			s.sums[x/s.fx] += uint64(v)
		}
	}
	s.rows++
	if s.rows == s.fy {
		s.flush()
	}
}

// flush écrit la ligne de sortie courante (moyenne arrondie) et remet à zéro.
func (s *scaler) flush() {
	if s.rows == 0 {
		return
	}
	for ox := 0; ox < s.outW; ox++ {
		cols := s.fx
		if rest := s.f.width - ox*s.fx; rest < cols {
			cols = rest
		}
		count := uint64(cols * s.rows)
		for c := 0; c < s.channels; c++ {
			i := ox*s.channels + c
			v := uint8((s.sums[i] + count/2) / count)
			s.sums[i] = 0
			if s.rgba != nil {
				p := s.rgba.PixOffset(ox, s.oy)
				s.rgba.Pix[p+c] = v
				s.rgba.Pix[p+3] = 0xff
			} else {
				s.gray.Pix[s.gray.PixOffset(ox, s.oy)] = v
			}
		}
	}
	s.rows = 0
	s.oy++
}

// finish termine la dernière ligne de sortie partielle et renvoie l'image.
func (s *scaler) finish() image.Image {
	s.flush()
	if s.rgba != nil {
		return s.rgba
	}
	return s.gray
}
