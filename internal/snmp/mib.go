// Package snmp implémente un agent SNMP v1/v2c minimal, en lecture seule, qui
// expose l'état d'une imprimante virtuelle (MIB-II système, Host Resources et
// Printer MIB).
package snmp

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gosnmp/gosnmp"

	"github.com/printpit/printpit/internal/printer"
)

// startTime sert au calcul de sysUpTime (démarrage du processus).
var startTime = time.Now()

// Var est une variable de la MIB.
type Var struct {
	OID   string
	Type  gosnmp.Asn1BER
	Value any
}

// Valeurs de hrDeviceStatus et hrPrinterStatus.
const (
	devRunning = 2
	devWarning = 3
	devDown    = 5

	prnOther = 1
	prnIdle  = 3
)

// MIB construit la table d'OID d'une imprimante, triée par ordre numérique des OID.
// Fonction pure (hors sysUpTime) : l'état vient du profil, aucune panne n'est consommée.
func MIB(p printer.Printer) []Var {
	descr := strings.TrimSpace(p.Make + " " + p.Model)
	var faults []printer.FaultType
	if p.Fault != nil {
		faults = append(faults, p.Fault.Type)
	}
	dev, prn, errState := stateOf(faults...)

	vars := []Var{
		{"1.3.6.1.2.1.1.1.0", gosnmp.OctetString, descr},
		{"1.3.6.1.2.1.1.2.0", gosnmp.ObjectIdentifier, "1.3.6.1.4.1.2699.1.2"},
		{"1.3.6.1.2.1.1.3.0", gosnmp.TimeTicks, uint32(time.Since(startTime) / (10 * time.Millisecond))},
		{"1.3.6.1.2.1.1.5.0", gosnmp.OctetString, p.Name},
		{"1.3.6.1.2.1.1.6.0", gosnmp.OctetString, p.Location},
		{"1.3.6.1.2.1.25.3.2.1.3.1", gosnmp.OctetString, descr},
		{"1.3.6.1.2.1.25.3.2.1.5.1", gosnmp.Integer, dev},
		{"1.3.6.1.2.1.25.3.5.1.1.1", gosnmp.Integer, prn},
		{"1.3.6.1.2.1.25.3.5.1.2.1", gosnmp.OctetString, errState},
		{"1.3.6.1.2.1.43.5.1.1.17.1", gosnmp.OctetString, serialOf(p.UUID)},
		{"1.3.6.1.2.1.43.8.2.1.12.1.1", gosnmp.OctetString, p.DefaultMedia},
	}
	slices.SortFunc(vars, func(a, b Var) int { return compareOID(a.OID, b.OID) })
	return vars
}

// stateOf combine les pannes actives : hrDeviceStatus (down > warning >
// running), hrPrinterStatus (other dès qu'une panne visible, sinon idle) et
// hrPrinterDetectedErrorState (OU des bits). Les pannes slow, reject et
// http-500 n'ont pas d'effet SNMP.
func stateOf(faults ...printer.FaultType) (device, status int, errorState []byte) {
	device, status = devRunning, prnIdle
	var bits byte
	for _, f := range faults {
		switch f {
		case printer.FaultMediaEmpty:
			bits |= 0x40 // noPaper
			device = devDown
		case printer.FaultDoorOpen:
			bits |= 0x08 // doorOpen
			device = devDown
		case printer.FaultOffline:
			bits |= 0x02 // offline
			device = devDown
		case printer.FaultPaused:
			if device != devDown {
				device = devWarning
			}
		default:
			continue
		}
		status = prnOther
	}
	return device, status, []byte{bits, 0x00}
}

// serialOf dérive le numéro de série : 12 premiers caractères hexadécimaux de
// l'UUID (sans tirets), en majuscules.
func serialOf(uuid string) string {
	s := strings.ToUpper(strings.ReplaceAll(uuid, "-", ""))
	if len(s) > 12 {
		s = s[:12]
	}
	return s
}

// parseOID convertit un OID (avec ou sans point initial) en composants ; ok
// vaut false si la syntaxe est invalide.
func parseOID(oid string) (parts []int, ok bool) {
	oid = strings.TrimPrefix(oid, ".")
	if oid == "" {
		return nil, true
	}
	for _, c := range strings.Split(oid, ".") {
		n, err := strconv.Atoi(c)
		if err != nil || n < 0 {
			return nil, false
		}
		parts = append(parts, n)
	}
	return parts, true
}

// compareOID compare deux OID composant par composant (ordre numérique, pas
// ordre des chaînes). Un OID invalide est traité comme vide.
func compareOID(a, b string) int {
	pa, _ := parseOID(a)
	pb, _ := parseOID(b)
	return slices.Compare(pa, pb)
}
