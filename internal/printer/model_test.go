package printer

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func validLabelPrinter() Printer {
	return Printer{
		Slug:         "zebra-1",
		Name:         "Zebra 1",
		Kind:         KindLabel,
		Origin:       OriginUI,
		Raw:          RawConfig{Enabled: true, Port: 9100},
		Languages:    []Language{LangZPL},
		Media:        []Media{{Name: "oe_4x6-label_4x6in", WidthMM: 101.6, HeightMM: 152.4}},
		DefaultMedia: "oe_4x6-label_4x6in",
		Resolutions:  []int{203},
	}
}

func TestValidate(t *testing.T) {
	p := validLabelPrinter()
	assert.NoError(t, p.Validate())
	for name, mut := range map[string]func(*Printer){
		"slug":         func(p *Printer) { p.Slug = "Zebra 1" },
		"port":         func(p *Printer) { p.Raw.Port = 80 },
		"defaultMedia": func(p *Printer) { p.DefaultMedia = "iso_a3_297x420mm" },
		"resolutions":  func(p *Printer) { p.Resolutions = nil },
		"languages":    func(p *Printer) { p.Languages = []Language{"klingon"} },
		"fault":        func(p *Printer) { p.Fault = &Fault{Type: "melt"} },
		"slowDelay":    func(p *Printer) { p.Fault = &Fault{Type: FaultSlow} },
		"kind":         func(p *Printer) { p.Kind = "plotter" },
		"mediaName":    func(p *Printer) { p.Media[0].Name = "" },
		"mediaWidth":   func(p *Printer) { p.Media[0].WidthMM = 0 },
		"mediaHeight":  func(p *Printer) { p.Media[0].HeightMM = -1 },
	} {
		t.Run(name, func(t *testing.T) {
			q := p
			q.Media = append([]Media(nil), p.Media...)
			mut(&q)
			assert.Error(t, q.Validate())
		})
	}
}

func TestValidateRawPortIgnoredWhenDisabled(t *testing.T) {
	p := validLabelPrinter()
	p.Raw = RawConfig{Enabled: false, Port: 0}
	assert.NoError(t, p.Validate())
}

func TestValidateAggregatesErrors(t *testing.T) {
	p := validLabelPrinter()
	p.Slug = "Bad Slug"
	p.Raw.Port = 80
	err := p.Validate()
	assert.ErrorContains(t, err, "slug")
	assert.ErrorContains(t, err, "port")
}

func TestConfigUUIDStable(t *testing.T) {
	assert.Equal(t, ConfigUUID("zebra-1"), ConfigUUID("zebra-1"))
	assert.NotEqual(t, ConfigUUID("zebra-1"), ConfigUUID("zebra-2"))
}

func TestPresetsAreValid(t *testing.T) {
	ids := []string{}
	for _, ps := range Presets() {
		ids = append(ids, ps.ID)
		p := ps.Printer
		p.Slug = "x"
		assert.NoError(t, p.Validate(), ps.ID)
	}
	assert.Equal(t, []string{"office-a4", "zebra-zd421-203", "zebra-300-100x150", "epson-tm-t88", "receipt-57"}, ids)
}
