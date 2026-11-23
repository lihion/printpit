package snmp

import (
	"testing"

	"github.com/gosnmp/gosnmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/printpit/printpit/internal/printer"
)

// officePrinter retourne le preset office-a4 complété (slug, UUID, emplacement).
func officePrinter(t *testing.T) printer.Printer {
	t.Helper()
	for _, pr := range printer.Presets() {
		if pr.ID == "office-a4" {
			p := pr.Printer
			p.Slug = "bureau"
			p.Name = "Imprimante du bureau"
			p.Location = "Salle 12"
			p.UUID = "12345678-9abc-def0-1234-56789abcdef0"
			return p
		}
	}
	t.Fatal("preset office-a4 introuvable")
	return printer.Printer{}
}

func find(t *testing.T, vars []Var, oid string) Var {
	t.Helper()
	for _, v := range vars {
		if v.OID == oid {
			return v
		}
	}
	t.Fatalf("OID %s absent", oid)
	return Var{}
}

func TestMIBValues(t *testing.T) {
	p := officePrinter(t)
	vars := MIB(p)

	assert.Equal(t, "HP LaserJet Pro M479fdw", find(t, vars, "1.3.6.1.2.1.1.1.0").Value)
	sysOID := find(t, vars, "1.3.6.1.2.1.1.2.0")
	assert.Equal(t, gosnmp.ObjectIdentifier, sysOID.Type)
	assert.Equal(t, "1.3.6.1.4.1.2699.1.2", sysOID.Value)
	up := find(t, vars, "1.3.6.1.2.1.1.3.0")
	assert.Equal(t, gosnmp.TimeTicks, up.Type)
	assert.IsType(t, uint32(0), up.Value)
	assert.Equal(t, "Imprimante du bureau", find(t, vars, "1.3.6.1.2.1.1.5.0").Value)
	assert.Equal(t, "Salle 12", find(t, vars, "1.3.6.1.2.1.1.6.0").Value)
	assert.Equal(t, "HP LaserJet Pro M479fdw", find(t, vars, "1.3.6.1.2.1.25.3.2.1.3.1").Value)
	assert.Equal(t, 2, find(t, vars, "1.3.6.1.2.1.25.3.2.1.5.1").Value)
	assert.Equal(t, 3, find(t, vars, "1.3.6.1.2.1.25.3.5.1.1.1").Value)
	assert.Equal(t, []byte{0x00, 0x00}, find(t, vars, "1.3.6.1.2.1.25.3.5.1.2.1").Value)
	assert.Equal(t, "123456789ABC", find(t, vars, "1.3.6.1.2.1.43.5.1.1.17.1").Value)
	assert.Equal(t, "iso_a4_210x297mm", find(t, vars, "1.3.6.1.2.1.43.8.2.1.12.1.1").Value)
}

func TestMIBSortedNumerically(t *testing.T) {
	vars := MIB(officePrinter(t))
	for i := 1; i < len(vars); i++ {
		assert.Negative(t, compareOID(vars[i-1].OID, vars[i].OID), "%s doit précéder %s", vars[i-1].OID, vars[i].OID)
	}
	// Ordre numérique, pas lexicographique de chaîne : .5.1 < .43 (« 25 » < « 43 » mais « 2.1.5 » vs « 4 »).
	assert.Negative(t, compareOID("1.3.6.1.2.1.25.3.2.1.5.1", "1.3.6.1.2.1.43.5.1.1.17.1"))
	assert.Negative(t, compareOID("1.3.6.1.2.1.9", "1.3.6.1.2.1.25"))
}

func TestMIBFaults(t *testing.T) {
	tests := []struct {
		name       string
		fault      *printer.Fault
		devStatus  int
		prnStatus  int
		errorState []byte
	}{
		{"aucune", nil, 2, 3, []byte{0x00, 0x00}},
		{"media-empty", &printer.Fault{Type: printer.FaultMediaEmpty}, 5, 1, []byte{0x40, 0x00}},
		{"door-open", &printer.Fault{Type: printer.FaultDoorOpen}, 5, 1, []byte{0x08, 0x00}},
		{"offline", &printer.Fault{Type: printer.FaultOffline}, 5, 1, []byte{0x02, 0x00}},
		{"paused", &printer.Fault{Type: printer.FaultPaused}, 3, 1, []byte{0x00, 0x00}},
		{"slow", &printer.Fault{Type: printer.FaultSlow, DelayMS: 10}, 2, 3, []byte{0x00, 0x00}},
		{"reject", &printer.Fault{Type: printer.FaultReject}, 2, 3, []byte{0x00, 0x00}},
		{"http-500", &printer.Fault{Type: printer.FaultHTTP500}, 2, 3, []byte{0x00, 0x00}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := officePrinter(t)
			p.Fault = tc.fault
			vars := MIB(p)
			assert.Equal(t, tc.devStatus, find(t, vars, "1.3.6.1.2.1.25.3.2.1.5.1").Value)
			assert.Equal(t, tc.prnStatus, find(t, vars, "1.3.6.1.2.1.25.3.5.1.1.1").Value)
			assert.Equal(t, tc.errorState, find(t, vars, "1.3.6.1.2.1.25.3.5.1.2.1").Value)
		})
	}
}

func TestStateCombinesFaults(t *testing.T) {
	dev, prn, bits := stateOf(printer.FaultMediaEmpty, printer.FaultDoorOpen, printer.FaultPaused)
	assert.Equal(t, 5, dev, "down l'emporte sur warning")
	assert.Equal(t, 1, prn)
	assert.Equal(t, []byte{0x48, 0x00}, bits)

	dev, _, _ = stateOf(printer.FaultPaused, printer.FaultSlow)
	assert.Equal(t, 3, dev, "warning l'emporte sur running")

	require.NotNil(t, bits)
}
