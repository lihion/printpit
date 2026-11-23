// Package job définit le modèle des travaux d'impression capturés.
package job

import (
	"time"

	"github.com/printpit/printpit/internal/printer"
)

// Status est l'issue d'un travail.
type Status string

const (
	StatusCompleted Status = "completed"
	StatusHeld      Status = "held"
	StatusRejected  Status = "rejected"
	StatusCanceled  Status = "canceled" // annulé par le client (depuis « held » uniquement)
)

// Job est un travail d'impression capturé.
type Job struct {
	ID             string            `json:"id"`     // ULID
	Number         int64             `json:"number"` // entier croissant unique : job-id IPP, numéro LPD
	PrinterSlug    string            `json:"printer"`
	Protocol       string            `json:"protocol"` // "raw" (plan 1), "ipp", "ipps", "lpd" (plan 2)
	ClientAddr     string            `json:"client"`
	Language       printer.Language  `json:"language"`
	DeclaredFormat string            `json:"declaredFormat,omitempty"`
	Size           int64             `json:"size"`
	Truncated      bool              `json:"truncated"`
	Pages          int               `json:"pages"` // pages ou étiquettes ; 0 = inconnu
	Status         Status            `json:"status"`
	Reason         string            `json:"reason,omitempty"`
	Attributes     map[string]string `json:"attributes,omitempty"`
	Renderable     bool              `json:"renderable"`
	ReceivedAt     time.Time         `json:"receivedAt"`
	CompletedAt    *time.Time        `json:"completedAt,omitempty"`
}

// Filter restreint ListJobs ; un champ vide ou nul signifie « pas de filtre ».
// Limit à 0 = pas de limite.
type Filter struct {
	Printer, Language string
	Protocol          string // "raw", "ipp", "ipps" ou "lpd"
	Status            Status
	Since, Until      time.Time
	Limit, Offset     int
}
