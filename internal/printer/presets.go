package printer

// Preset est un modèle d'imprimante prédéfini.
type Preset struct {
	ID      string  `json:"id"`
	Label   string  `json:"label"`
	Printer Printer `json:"printer"`
}

// Presets retourne les modèles prédéfinis, dans un ordre stable.
func Presets() []Preset {
	raw := RawConfig{Enabled: true, Port: 9100}
	return []Preset{
		{
			ID:    "office-a4",
			Label: "Bureautique A4 couleur recto-verso",
			Printer: Printer{
				Name:      "Bureautique A4 couleur recto-verso",
				Make:      "HP",
				Model:     "LaserJet Pro M479fdw",
				Kind:      KindDocument,
				Raw:       raw,
				IPP:       ToggleConfig{Enabled: true},
				MDNS:      true,
				Languages: []Language{LangPDF, LangPostScript, LangPCL, LangPWGRaster, LangURF, LangText},
				Media: []Media{
					{Name: "iso_a4_210x297mm", WidthMM: 210, HeightMM: 297},
					{Name: "na_letter_8.5x11in", WidthMM: 215.9, HeightMM: 279.4},
					{Name: "iso_a5_148x210mm", WidthMM: 148, HeightMM: 210},
				},
				DefaultMedia: "iso_a4_210x297mm",
				Resolutions:  []int{300, 600},
				Color:        true,
				Duplex:       true,
			},
		},
		{
			ID:    "zebra-zd421-203",
			Label: "Zebra ZD421 203 dpi 4×6",
			Printer: Printer{
				Name:         "Zebra ZD421 203 dpi 4×6",
				Make:         "Zebra",
				Model:        "ZD421-203dpi",
				Kind:         KindLabel,
				Raw:          raw,
				MDNS:         true,
				Languages:    []Language{LangZPL, LangEPL},
				Media:        []Media{{Name: "oe_4x6-label_4x6in", WidthMM: 101.6, HeightMM: 152.4}},
				DefaultMedia: "oe_4x6-label_4x6in",
				Resolutions:  []int{203},
			},
		},
		{
			ID:    "zebra-300-100x150",
			Label: "Zebra 300 dpi 100×150",
			Printer: Printer{
				Name:         "Zebra 300 dpi 100×150",
				Make:         "Zebra",
				Model:        "ZT411-300dpi",
				Kind:         KindLabel,
				Raw:          raw,
				MDNS:         true,
				Languages:    []Language{LangZPL},
				Media:        []Media{{Name: "om_100x150mm_100x150mm", WidthMM: 100, HeightMM: 150}},
				DefaultMedia: "om_100x150mm_100x150mm",
				Resolutions:  []int{300},
			},
		},
		{
			ID:    "epson-tm-t88",
			Label: "Epson TM-T88 80 mm",
			Printer: Printer{
				Name:         "Epson TM-T88 80 mm",
				Make:         "EPSON",
				Model:        "TM-T88VI",
				Kind:         KindReceipt,
				Raw:          raw,
				MDNS:         true,
				Languages:    []Language{LangESCPOS, LangText},
				Media:        []Media{{Name: "roll_max_80x3276mm", WidthMM: 80, HeightMM: 0}},
				DefaultMedia: "roll_max_80x3276mm",
				Resolutions:  []int{203},
			},
		},
		{
			ID:    "receipt-57",
			Label: "Ticket 57 mm",
			Printer: Printer{
				Name:         "Ticket 57 mm",
				Make:         "Generic",
				Model:        "POS-58",
				Kind:         KindReceipt,
				Raw:          raw,
				MDNS:         true,
				Languages:    []Language{LangESCPOS, LangText},
				Media:        []Media{{Name: "roll_max_57x3276mm", WidthMM: 57, HeightMM: 0}},
				DefaultMedia: "roll_max_57x3276mm",
				Resolutions:  []int{203},
			},
		},
	}
}
