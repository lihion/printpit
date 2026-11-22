// Package ipp construit les attributs IPP Everywhere d'une imprimante virtuelle
// à partir de son profil. Ce fichier traite l'état et les codes de statut.
package ipp

import (
	"github.com/OpenPrinting/goipp"
	"github.com/printpit/printpit/internal/printer"
)

// États d'imprimante IPP (printer-state).
const (
	StateIdle       = 3
	StateProcessing = 4
	StateStopped    = 5
)

// StateFromFault traduit une panne simulée en printer-state et printer-state-reasons.
func StateFromFault(f *printer.Fault) (state int, reasons []string) {
	if f == nil {
		return StateIdle, []string{"none"}
	}
	switch f.Type {
	case printer.FaultOffline:
		return StateStopped, []string{"offline-report"}
	case printer.FaultPaused:
		return StateStopped, []string{"paused"}
	case printer.FaultMediaEmpty:
		return StateStopped, []string{"media-empty-error"}
	case printer.FaultDoorOpen:
		return StateStopped, []string{"door-open-error"}
	default: // slow, reject, http-500 : l'imprimante reste disponible
		return StateIdle, []string{"none"}
	}
}

var statusByName = map[string]goipp.Status{
	"successful-ok":                                   goipp.StatusOk,
	"client-error-bad-request":                        goipp.StatusErrorBadRequest,
	"client-error-forbidden":                          goipp.StatusErrorForbidden,
	"client-error-not-authenticated":                  goipp.StatusErrorNotAuthenticated,
	"client-error-not-authorized":                     goipp.StatusErrorNotAuthorized,
	"client-error-not-possible":                       goipp.StatusErrorNotPossible,
	"client-error-timeout":                            goipp.StatusErrorTimeout,
	"client-error-not-found":                          goipp.StatusErrorNotFound,
	"client-error-gone":                               goipp.StatusErrorGone,
	"client-error-document-format-not-supported":      goipp.StatusErrorDocumentFormatNotSupported,
	"client-error-attributes-or-values-not-supported": goipp.StatusErrorAttributesOrValues,
	"server-error-internal-error":                     goipp.StatusErrorInternal,
	"server-error-operation-not-supported":            goipp.StatusErrorOperationNotSupported,
	"server-error-service-unavailable":                goipp.StatusErrorServiceUnavailable,
	"server-error-device-error":                       goipp.StatusErrorDevice,
	"server-error-temporary-error":                    goipp.StatusErrorTemporary,
	"server-error-not-accepting-jobs":                 goipp.StatusErrorNotAcceptingJobs,
	"server-error-busy":                               goipp.StatusErrorBusy,
}

// StatusByName retourne le code de statut IPP associé à un nom (ex. « server-error-busy »).
func StatusByName(name string) (goipp.Status, bool) {
	s, ok := statusByName[name]
	return s, ok
}
