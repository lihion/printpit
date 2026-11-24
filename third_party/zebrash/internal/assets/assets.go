package assets

import (
	_ "embed"
)

// Police ZPL « 0 » : dérivée de Roboto Condensed Bold (SIL OFL 1.1), recalée sur
// la hauteur de capitale de la police d'origine. Remplace dans cette copie la
// HelveticaBoldCondensedCustom du module amont (police Adobe sans licence de
// redistribution). Générée par scripts/build-zpl-fonts.
//
//go:embed fonts/PrintpitZPL0-Bold.ttf
var FontHelveticaBold []byte

//go:embed fonts/DejaVuSansMono.ttf
var FontDejavuSansMono []byte

//go:embed fonts/DejaVuSansMonoBold.ttf
var FontDejavuSansMonoBold []byte

// Police ZPL « GS » (A ®, B ©, C ™, D marque UL, E marque CSA), dessinée à partir
// de la police « 0 » ci-dessus (SIL OFL 1.1). Remplace ZplGSCustom (origine non
// précisée en amont). Générée par scripts/build-zpl-fonts.
//
//go:embed fonts/PrintpitZPLGS.ttf
var FontZplGS []byte
