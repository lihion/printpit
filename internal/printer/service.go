package printer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/printpit/printpit/internal/events"
)

var (
	// ErrConflict signale un slug ou un port RAW déjà utilisé.
	ErrConflict = errors.New("conflit")
	// ErrReadOnly signale une imprimante issue de la configuration, non modifiable via l'IHM.
	ErrReadOnly = errors.New("imprimante en lecture seule (définie par la configuration)")
)

// Repository est la persistance requise par le service (satisfaite par store.Store).
type Repository interface {
	SavePrinter(ctx context.Context, p Printer) error
	GetPrinter(ctx context.Context, slug string) (Printer, error)
	ListPrinters(ctx context.Context) ([]Printer, error)
	DeletePrinter(ctx context.Context, slug string) error
}

// Service gère les imprimantes : cache mémoire, persistance et événements.
type Service struct {
	repo Repository
	bus  *events.Bus

	mu       sync.RWMutex
	printers map[string]Printer

	cbMu    sync.Mutex
	onClear []func(slug string)
}

// NewService crée un service sans imprimante chargée ; appeler Load ensuite.
func NewService(repo Repository, bus *events.Bus) *Service {
	return &Service{repo: repo, bus: bus, printers: make(map[string]Printer)}
}

// clone copie la panne pour que l'appelant ne partage pas l'état interne.
func clone(p Printer) Printer {
	if p.Fault != nil {
		f := *p.Fault
		p.Fault = &f
	}
	return p
}

// Load charge les imprimantes persistées en mémoire.
func (s *Service) Load(ctx context.Context) error {
	list, err := s.repo.ListPrinters(ctx)
	if err != nil {
		return fmt.Errorf("chargement des imprimantes : %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.printers = make(map[string]Printer, len(list))
	for _, p := range list {
		s.printers[p.Slug] = p
	}
	return nil
}

// List retourne les imprimantes triées par slug.
func (s *Service) List() []Printer {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sortedLocked()
}

func (s *Service) sortedLocked() []Printer {
	out := make([]Printer, 0, len(s.printers))
	for _, p := range s.printers {
		out = append(out, clone(p))
	}
	slices.SortFunc(out, func(a, b Printer) int { return strings.Compare(a.Slug, b.Slug) })
	return out
}

// Get retourne l'imprimante du slug donné.
func (s *Service) Get(slug string) (Printer, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.printers[slug]
	return clone(p), ok
}

// checkRawPortLocked vérifie qu'aucune autre imprimante (hors slug) n'utilise le même port RAW.
func (s *Service) checkRawPortLocked(p Printer) error {
	if !p.Raw.Enabled {
		return nil
	}
	for _, o := range s.printers {
		if o.Slug != p.Slug && o.Raw.Enabled && o.Raw.Port == p.Raw.Port {
			return fmt.Errorf("%w : port %d déjà utilisé par « %s »", ErrConflict, p.Raw.Port, o.Slug)
		}
	}
	return nil
}

func (s *Service) publish(typ string, data any) {
	s.bus.Publish(events.Event{Type: typ, Data: data})
}

// Create ajoute une imprimante issue de l'IHM (Origin=ui, UUID aléatoire).
func (s *Service) Create(ctx context.Context, p Printer) (Printer, error) {
	p.Origin = OriginUI
	p.UUID = uuid.NewString()
	if err := p.Validate(); err != nil {
		return Printer{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.printers[p.Slug]; ok {
		return Printer{}, fmt.Errorf("%w : slug « %s » déjà utilisé", ErrConflict, p.Slug)
	}
	if err := s.checkRawPortLocked(p); err != nil {
		return Printer{}, err
	}
	if err := s.repo.SavePrinter(ctx, p); err != nil {
		return Printer{}, err
	}
	s.printers[p.Slug] = clone(p)
	s.publish(events.PrinterCreated, clone(p))
	return clone(p), nil
}

// Update remplace la définition d'une imprimante UI ; UUID, Origin et Fault sont conservés.
func (s *Service) Update(ctx context.Context, slug string, p Printer) (Printer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.printers[slug]
	if !ok {
		return Printer{}, fmt.Errorf("imprimante « %s » : %w", slug, ErrNotFound)
	}
	if cur.Origin == OriginConfig {
		return Printer{}, fmt.Errorf("imprimante « %s » : %w", slug, ErrReadOnly)
	}
	p.Slug = slug
	p.UUID = cur.UUID
	p.Origin = cur.Origin
	p.Fault = cur.Fault
	if err := p.Validate(); err != nil {
		return Printer{}, err
	}
	if err := s.checkRawPortLocked(p); err != nil {
		return Printer{}, err
	}
	if err := s.repo.SavePrinter(ctx, p); err != nil {
		return Printer{}, err
	}
	s.printers[slug] = clone(p)
	s.publish(events.PrinterUpdated, clone(p))
	return clone(p), nil
}

// Delete supprime une imprimante UI.
func (s *Service) Delete(ctx context.Context, slug string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.printers[slug]
	if !ok {
		return fmt.Errorf("imprimante « %s » : %w", slug, ErrNotFound)
	}
	if cur.Origin == OriginConfig {
		return fmt.Errorf("imprimante « %s » : %w", slug, ErrReadOnly)
	}
	if err := s.repo.DeletePrinter(ctx, slug); err != nil {
		return err
	}
	delete(s.printers, slug)
	s.publish(events.PrinterDeleted, slug)
	return nil
}

// SetFault active une panne (autorisé aussi sur les imprimantes de configuration).
//
// Si la panne remplacée retenait les travaux et que la nouvelle ne les retient
// pas, les travaux retenus sont libérés (comme après ClearFault).
func (s *Service) SetFault(ctx context.Context, slug string, f Fault) (Printer, error) {
	p, released, err := s.setFault(ctx, slug, f)
	if err != nil {
		return Printer{}, err
	}
	if released {
		s.notifyCleared(slug)
	}
	return p, nil
}

func (s *Service) setFault(ctx context.Context, slug string, f Fault) (_ Printer, released bool, _ error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.printers[slug]
	if !ok {
		return Printer{}, false, fmt.Errorf("imprimante « %s » : %w", slug, ErrNotFound)
	}
	wasHolding := holdsJobs(cur.Fault)
	cur.Fault = &f
	if err := cur.Validate(); err != nil {
		return Printer{}, false, err
	}
	if err := s.repo.SavePrinter(ctx, cur); err != nil {
		return Printer{}, false, err
	}
	s.printers[slug] = clone(cur)
	s.publish(events.PrinterUpdated, clone(cur))
	released = wasHolding && !holdsJobs(&f)
	return clone(cur), released, nil
}

// holdsJobs indique si la panne retient les travaux (ils restent « held » tant
// qu'elle est active).
func holdsJobs(f *Fault) bool {
	if f == nil {
		return false
	}
	return slices.Contains(onceForbidden, f.Type)
}

// notifyCleared appelle les abonnés d'OnFaultCleared (hors verrou du service).
func (s *Service) notifyCleared(slug string) {
	s.cbMu.Lock()
	cbs := slices.Clone(s.onClear)
	s.cbMu.Unlock()
	for _, cb := range cbs {
		cb(slug)
	}
}

// ClearFault retire la panne et notifie les abonnés d'OnFaultCleared.
func (s *Service) ClearFault(ctx context.Context, slug string) (Printer, error) {
	p, err := s.removeFault(ctx, slug)
	if err != nil {
		return Printer{}, err
	}
	s.notifyCleared(slug)
	return p, nil
}

func (s *Service) removeFault(ctx context.Context, slug string) (Printer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.printers[slug]
	if !ok {
		return Printer{}, fmt.Errorf("imprimante « %s » : %w", slug, ErrNotFound)
	}
	cur.Fault = nil
	if err := s.repo.SavePrinter(ctx, cur); err != nil {
		return Printer{}, err
	}
	s.printers[slug] = cur
	s.publish(events.PrinterUpdated, clone(cur))
	return clone(cur), nil
}

// ConsumeFault retourne la panne active ; si elle est « Once », la retire
// atomiquement (un seul appelant concurrent la reçoit), persistée + événement.
// Une panne « once » ne retient jamais les travaux (onceForbidden) : sa
// consommation n'a donc aucun travail retenu à libérer.
func (s *Service) ConsumeFault(slug string) *Fault {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.printers[slug]
	if !ok || cur.Fault == nil {
		return nil
	}
	f := *cur.Fault
	if !f.Once || slices.Contains(onceForbidden, f.Type) {
		return &f
	}
	cur.Fault = nil
	if err := s.repo.SavePrinter(context.Background(), cur); err != nil {
		// Fail-closed : la panne est tout de même consommée (cache) et rendue à l'appelant.
		slog.Default().Error("persistance de la consommation de panne impossible", "slug", slug, "err", err)
	}
	s.printers[slug] = cur
	s.publish(events.PrinterUpdated, clone(cur))
	return &f
}

// Identify publie printer.identified (opération IPP Identify-Printer) ;
// renvoie false si l'imprimante est inconnue.
func (s *Service) Identify(slug string) bool {
	if _, ok := s.Get(slug); !ok {
		return false
	}
	s.publish(events.PrinterIdentified, slug)
	return true
}

// OnFaultCleared abonne un callback appelé après chaque ClearFault.
func (s *Service) OnFaultCleared(fn func(slug string)) {
	s.cbMu.Lock()
	defer s.cbMu.Unlock()
	s.onClear = append(s.onClear, fn)
}

// Sync aligne les imprimantes de configuration sur cfg : les imprimantes
// config absentes sont supprimées, les autres créées ou écrasées (UUID dérivé
// du slug, panne existante conservée) ; les imprimantes UI non concernées sont intactes.
func (s *Service) Sync(ctx context.Context, cfg []Printer) error {
	wanted := make(map[string]Printer, len(cfg))
	for _, p := range cfg {
		p.Origin = OriginConfig
		p.UUID = ConfigUUID(p.Slug)
		if err := p.Validate(); err != nil {
			return fmt.Errorf("imprimante « %s » : %w", p.Slug, err)
		}
		if _, dup := wanted[p.Slug]; dup {
			return fmt.Errorf("%w : slug « %s » dupliqué dans la configuration", ErrConflict, p.Slug)
		}
		wanted[p.Slug] = p
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// État final simulé pour vérifier les ports RAW avant toute écriture.
	final := make(map[string]Printer, len(s.printers)+len(wanted))
	for slug, p := range s.printers {
		if p.Origin != OriginConfig {
			final[slug] = p
		}
	}
	for slug, p := range wanted {
		final[slug] = p
	}
	ports := make(map[int]string)
	for _, p := range final {
		if !p.Raw.Enabled {
			continue
		}
		if other, ok := ports[p.Raw.Port]; ok {
			a, b := other, p.Slug
			if a > b {
				a, b = b, a
			}
			return fmt.Errorf("%w : port %d utilisé par « %s » et « %s »", ErrConflict, p.Raw.Port, a, b)
		}
		ports[p.Raw.Port] = p.Slug
	}

	// Suppressions des imprimantes config absentes du YAML.
	for slug, p := range s.printers {
		if _, keep := wanted[slug]; p.Origin == OriginConfig && !keep {
			if err := s.repo.DeletePrinter(ctx, slug); err != nil {
				return err
			}
			delete(s.printers, slug)
			s.publish(events.PrinterDeleted, slug)
		}
	}
	// Créations / mises à jour.
	for _, slug := range slices.Sorted(mapsKeys(wanted)) {
		p := wanted[slug]
		cur, exists := s.printers[slug]
		if exists {
			p.Fault = cur.Fault
		}
		if err := s.repo.SavePrinter(ctx, p); err != nil {
			return err
		}
		s.printers[slug] = clone(p)
		if exists {
			s.publish(events.PrinterUpdated, clone(p))
		} else {
			s.publish(events.PrinterCreated, clone(p))
		}
	}
	return nil
}
