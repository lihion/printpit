package raw

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/printer"
)

func zebra(fault printer.FaultType) printer.Printer {
	p := printer.Presets()[1].Printer
	if fault != "" {
		p.Fault = &printer.Fault{Type: fault}
	}
	return p
}

func receipt(fault printer.FaultType) printer.Printer {
	p := zebra(fault)
	p.Kind = printer.KindReceipt
	return p
}

func respond(p printer.Printer, st *ConnState, s string) string {
	return string(NewStatusResponder().Respond(p, st, []byte(s)))
}

func TestZPLHostStatus(t *testing.T) {
	r := respond(zebra(""), &ConnState{}, "~HS")
	assert.Equal(t,
		"\x02030,0,0,1218,000,0,0,0,000,0,0,0\x03\r\n\x02000,0,0,0,0,2,6,0,00000000,1,000\x03\r\n\x021234,0\x03\r\n", r)
	assert.Contains(t, respond(zebra(printer.FaultMediaEmpty), &ConnState{}, "~HS"), "\x02030,1,0,1218")
	assert.Contains(t, respond(zebra(printer.FaultPaused), &ConnState{}, "~HS"), "\x02030,0,1,1218")
	assert.Contains(t, respond(zebra(printer.FaultDoorOpen), &ConnState{}, "~HS"), "\x02000,0,1,0,0,2,6")
}

func TestZPLHostIdentification(t *testing.T) {
	assert.Equal(t, "\x02ZD421-203dpi,V84.20.18Z,8,8192KB\x03\r\n", respond(zebra(""), &ConnState{}, "~HI"))
}

func TestZPLHQESDoorOpen(t *testing.T) {
	assert.Contains(t, respond(zebra(printer.FaultDoorOpen), &ConnState{}, "~HQES"), "ERRORS:         1 00000000 00000004")
	assert.Contains(t, respond(zebra(printer.FaultMediaEmpty), &ConnState{}, "~HQES"), "ERRORS:         1 00000000 00000001")
	assert.Contains(t, respond(zebra(""), &ConnState{}, "~HQES"), "ERRORS:         0 00000000 00000000")
}

func TestEscPosDLEEOT(t *testing.T) {
	assert.Equal(t, "\x12", respond(receipt(""), &ConnState{}, "\x10\x04\x01"))
	assert.Equal(t, "\x72", respond(receipt(printer.FaultMediaEmpty), &ConnState{}, "\x10\x04\x04"))
	assert.Equal(t, "\x56", respond(receipt(printer.FaultDoorOpen), &ConnState{}, "\x10\x04\x02"))
	assert.Equal(t, "\x1a", respond(receipt(printer.FaultPaused), &ConnState{}, "\x10\x04\x01"))
	assert.Equal(t, "\x12", respond(receipt(""), &ConnState{}, "\x10\x04\x03"))
}

func TestEscPosASB(t *testing.T) {
	st := &ConnState{}
	assert.Equal(t, "\x10\x00\x00\x00", respond(receipt(""), st, "\x1d\x61\x0f"))
	assert.True(t, st.asb)
	assert.Equal(t, "\x18\x00\x0c\x00", respond(receipt(printer.FaultMediaEmpty), st, "\x1d\x61\x01"))
	assert.Equal(t, "\x38\x00\x00\x00", respond(receipt(printer.FaultDoorOpen), st, "\x1d\x61\x01"))
	assert.Equal(t, "", respond(receipt(""), st, "\x1d\x61\x00"))
	assert.False(t, st.asb)
}

func TestSplitQuery(t *testing.T) {
	st := &ConnState{}
	assert.Equal(t, "", respond(zebra(""), st, "~H"))
	assert.Contains(t, respond(zebra(""), st, "S"), "\x02030,")
	assert.Empty(t, st.tail)
	assert.Equal(t, "", respond(zebra(""), st, "~HQ"))
	assert.Contains(t, respond(zebra(""), st, "ES"), "PRINTER STATUS")

	st = &ConnState{}
	assert.Equal(t, "", respond(receipt(""), st, "\x10\x04"))
	assert.Equal(t, "\x12", respond(receipt(""), st, "\x01"))
}

func TestResponderIgnoresOtherKinds(t *testing.T) {
	p := zebra("")
	p.Kind = printer.KindDocument
	require.Nil(t, NewStatusResponder().Respond(p, &ConnState{}, []byte("~HS")))
}
