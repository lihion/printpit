package render

import (
	"image/color"

	"github.com/boombuler/barcode"
	"github.com/boombuler/barcode/code128"
	"github.com/boombuler/barcode/code39"
	"github.com/boombuler/barcode/ean"
	"github.com/boombuler/barcode/qr"
)

// Symbology est un type de code-barres linéaire, commun aux moteurs
// d'étiquettes et de tickets.
type Symbology int

// Types de codes-barres linéaires pris en charge par Encode1D.
const (
	Code128 Symbology = iota + 1
	Code39
	EAN13
	UPCA
)

const (
	// MaxBarcodeData borne les données d'un code-barres linéaire.
	MaxBarcodeData = 4096
	// MaxQRData est la capacité maximale d'un QR (mode numérique, version 40).
	MaxQRData = 7089
)

// Encode1D encode data en code-barres linéaire ; nil si le type est inconnu,
// si data est vide, dépasse MaxBarcodeData ou n'est pas encodable.
func Encode1D(sym Symbology, data string) barcode.Barcode {
	if data == "" || len(data) > MaxBarcodeData {
		return nil
	}
	var bc barcode.Barcode
	var err error
	switch sym {
	case Code128:
		bc, err = code128.Encode(data)
	case Code39:
		bc, err = code39.Encode(data, false, true)
	case EAN13:
		bc, err = ean.Encode(data)
	case UPCA:
		bc, err = ean.Encode("0" + data) // UPC-A = EAN-13 précédé d'un zéro
	default:
		return nil
	}
	if err != nil {
		return nil
	}
	return bc
}

// EncodeQR encode data en QR (mode choisi automatiquement) ; nil si data est
// vide, dépasse MaxQRData ou n'est pas encodable.
func EncodeQR(data string, level qr.ErrorCorrectionLevel) barcode.Barcode {
	if data == "" || len(data) > MaxQRData {
		return nil
	}
	bc, err := qr.Encode(data, level, qr.Auto)
	if err != nil {
		return nil
	}
	return bc
}

// IsDark indique si un module de code-barres est noir.
func IsDark(c color.Color) bool {
	r, g, b, _ := c.RGBA()
	return r+g+b < 3*0x8000
}
