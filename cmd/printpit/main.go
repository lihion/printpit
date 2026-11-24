// Commande printpit : imprimante virtuelle qui capture les travaux d'impression.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/printpit/printpit/internal/api"
	"github.com/printpit/printpit/internal/config"
	"github.com/printpit/printpit/internal/events"
	"github.com/printpit/printpit/internal/ipp"
	"github.com/printpit/printpit/internal/job"
	"github.com/printpit/printpit/internal/lpd"
	"github.com/printpit/printpit/internal/mdns"
	"github.com/printpit/printpit/internal/printer"
	"github.com/printpit/printpit/internal/raw"
	"github.com/printpit/printpit/internal/render"
	"github.com/printpit/printpit/internal/render/epl"
	"github.com/printpit/printpit/internal/render/escpos"
	"github.com/printpit/printpit/internal/render/ghost"
	"github.com/printpit/printpit/internal/render/raster"
	"github.com/printpit/printpit/internal/render/zpl"
	"github.com/printpit/printpit/internal/services"
	"github.com/printpit/printpit/internal/snmp"
	"github.com/printpit/printpit/internal/store"
	"github.com/printpit/printpit/internal/tlsmux"
	"github.com/printpit/printpit/internal/webui"
)

// version est positionnée à la compilation (-ldflags "-X main.version=...").
var version = "dev"

const (
	purgeInterval   = time.Minute
	shutdownTimeout = 5 * time.Second
)

func main() {
	args := os.Args[1:]
	if len(args) > 1 || (len(args) == 1 && args[0] != "healthcheck" && args[0] != "version") {
		fmt.Fprintln(os.Stderr, "usage : printpit [healthcheck|version]")
		os.Exit(2)
	}
	if len(args) == 1 && args[0] == "version" {
		fmt.Println(version)
		return
	}

	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "printpit : configuration invalide : %v\n", err)
		os.Exit(1)
	}

	if len(args) == 1 {
		if err := healthcheck(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "printpit : healthcheck en échec : %v\n", err)
			os.Exit(1)
		}
		return
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg, logger, nil); err != nil {
		logger.Error("arrêt sur erreur", "erreur", err)
		os.Exit(1)
	}
}

// variantFor annonce « full » si gs et gpcl6 sont tous deux présents.
func variantFor(gs, gpcl6 string) string {
	if gs != "" && gpcl6 != "" {
		return "full"
	}
	return "latest"
}

// healthcheck interroge l'API locale ; une réponse 200 est attendue.
func healthcheck(cfg config.Config) error {
	_, port, err := net.SplitHostPort(cfg.UIAddr)
	if err != nil {
		return fmt.Errorf("adresse IHM %q invalide : %w", cfg.UIAddr, err)
	}
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+port+"/api/v1/health", nil)
	if err != nil {
		return err
	}
	if cfg.UIAuthUser != "" {
		req.SetBasicAuth(cfg.UIAuthUser, cfg.UIAuthPass)
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("code HTTP %d", resp.StatusCode)
	}
	return nil
}

// run assemble les composants et bloque jusqu'à l'annulation de ctx.
// ready (optionnel) reçoit l'adresse réelle d'écoute de l'IHM une fois le listener HTTP lié.
func run(ctx context.Context, cfg config.Config, logger *slog.Logger, ready func(addr string)) (err error) {
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("ouverture du stockage : %w", err)
	}
	defer func() {
		if cerr := st.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("fermeture du stockage : %w", cerr)
		}
	}()

	bus := events.NewBus()
	printers := printer.NewService(st, bus)
	if err := printers.Load(ctx); err != nil {
		return fmt.Errorf("chargement des imprimantes : %w", err)
	}
	if cfg.ConfigFile != "" {
		fromFile, err := printer.LoadYAML(cfg.ConfigFile)
		if err != nil {
			return fmt.Errorf("fichier de configuration %s : %w", cfg.ConfigFile, err)
		}
		if err := printers.Sync(ctx, fromFile); err != nil {
			return fmt.Errorf("synchronisation du fichier de configuration %s : %w", cfg.ConfigFile, err)
		}
	}
	jobs := job.NewService(st, printers, bus, cfg.MaxJobSize, time.Now)
	if err := jobs.Init(ctx); err != nil {
		return err
	}
	// File de rendu des aperçus ; les moteurs s'enregistrent dans le registre.
	renderers := render.NewRegistry()
	renderers.Register(printer.LangPWGRaster, raster.PWG{})
	renderers.Register(printer.LangURF, raster.URF{})
	renderers.Register(printer.LangZPL, zpl.Renderer{})
	renderers.Register(printer.LangEPL, epl.Renderer{})
	renderers.Register(printer.LangESCPOS, escpos.Renderer{})
	// Ghostscript et GhostPCL (image full) : PostScript, PDF et PCL côté serveur.
	gsBin, gpcl6Bin := ghost.Detect()
	tmpDir := filepath.Join(cfg.DataDir, "tmp")
	if gsBin != "" {
		renderers.Register(printer.LangPostScript, ghost.Renderer{Bin: gsBin, TmpDir: tmpDir})
		renderers.Register(printer.LangPDF, ghost.Renderer{Bin: gsBin, TmpDir: tmpDir})
	}
	if gpcl6Bin != "" {
		renderers.Register(printer.LangPCL, ghost.Renderer{Bin: gpcl6Bin, TmpDir: tmpDir})
	}
	variant := variantFor(gsBin, gpcl6Bin)
	renderQueue := render.NewQueue(renderers, jobs, printers, st, render.QueueOptions{
		Workers:  cfg.RenderWorkers,
		Timeout:  cfg.RenderTimeout,
		MaxPages: cfg.RenderMaxPages,
		DPI:      cfg.RenderDPI,
	}, logger)
	jobs.SetRenderer(renderQueue)

	// Certificat TLS : une erreur (fichiers fournis illisibles) est fatale au démarrage.
	var tlsCfg *tls.Config
	if cfg.IPPAddr != "" {
		if tlsCfg, err = tlsmux.LoadOrCreate(cfg.DataDir, cfg.TLSCert, cfg.TLSKey, cfg.Hostname, cfg.MDNSHost+".local"); err != nil {
			return err
		}
	}

	// Le gestionnaire RAW et la purge s'arrêtent avec runCtx.
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	rawMgr := raw.NewManager(printers, jobs, bus, cfg.RawIdleTimeout, logger)
	var wg sync.WaitGroup
	rawErr := make(chan error, 1)
	wg.Add(3)
	go func() {
		defer wg.Done()
		rawErr <- rawMgr.Run(runCtx)
	}()
	go func() {
		defer wg.Done()
		if e := renderQueue.Run(runCtx); e != nil {
			logger.Error("file de rendu arrêtée", "erreur", e)
		}
	}()
	go func() {
		defer wg.Done()
		retentionLoop(runCtx, st, cfg, logger)
	}()
	// Quoi qu'il arrive, on arrête les goroutines avant la fermeture du store (defer ci-dessus, LIFO).
	defer func() {
		cancelRun()
		wg.Wait()
	}()

	// État des services réseau (chaque service renseigne son entrée au démarrage).
	svc := services.NewRegistry()

	ln, err := net.Listen("tcp", cfg.UIAddr)
	if err != nil {
		return fmt.Errorf("écoute de l'IHM sur %s : %w", cfg.UIAddr, err)
	}
	// baseCtx est annulé avant Shutdown pour terminer les flux SSE et les attentes longues.
	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	srv := &http.Server{
		Handler: api.NewServer(api.Deps{
			Printers: printers,
			Jobs:     jobs,
			Raw:      rawMgr,
			Bus:      bus,
			Services: svc,
			Variant:  variant,
			AuthUser: cfg.UIAuthUser,
			AuthPass: cfg.UIAuthPass,
		}, webui.Handler()),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	// Serveur IPP/IPPS sur un port unique ; un échec d'écoute est signalé sans arrêter le reste.
	var ippSrv *http.Server
	ippPort := 0 // port annoncé en mDNS ; 0 tant que IPP n'écoute pas
	if cfg.IPPAddr == "" {
		svc.Set("ipp", services.Status{})
	} else {
		adminPort := 0
		if _, p, e := net.SplitHostPort(cfg.UIAddr); e == nil {
			adminPort, _ = strconv.Atoi(p)
		}
		ippHandler := ipp.NewServer(printers, jobs, cfg.DataDir, cfg.MaxJobSize, cfg.Hostname, adminPort, logger)
		if ippLn, e := tlsmux.Listen(cfg.IPPAddr, tlsCfg); e != nil {
			logger.Error("écoute IPP impossible", "adresse", cfg.IPPAddr, "erreur", e)
			svc.Set("ipp", services.Status{Enabled: true, Addr: cfg.IPPAddr, Error: e.Error()})
		} else {
			ippSrv = &http.Server{
				Handler:           ippHandler.Handler(),
				ReadHeaderTimeout: 10 * time.Second,
				MaxHeaderBytes:    1 << 20,
				BaseContext:       func(net.Listener) context.Context { return baseCtx },
				ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelDebug),
			}
			if ta, ok := ippLn.Addr().(*net.TCPAddr); ok {
				ippPort = ta.Port
			}
			svc.Set("ipp", services.Status{Enabled: true, Listening: true, Addr: ippLn.Addr().String()})
			logger.Info("IPP/IPPS à l'écoute", "adresse", ippLn.Addr().String())
			wg.Add(2)
			go func() {
				defer wg.Done()
				ippHandler.Run(runCtx)
			}()
			go func() {
				defer wg.Done()
				if e := ippSrv.Serve(ippLn); !errors.Is(e, http.ErrServerClosed) {
					logger.Error("serveur IPP arrêté", "erreur", e)
					svc.Set("ipp", services.Status{Enabled: true, Addr: cfg.IPPAddr, Error: e.Error()})
				}
			}()
		}
	}

	// Serveur LPD (RFC 1179) ; un échec d'écoute est signalé sans arrêter le reste.
	lpdPort := 0 // port annoncé en mDNS ; 0 tant que LPD n'écoute pas
	if cfg.LPDAddr == "" {
		svc.Set("lpd", services.Status{})
	} else if lpdLn, e := net.Listen("tcp", cfg.LPDAddr); e != nil {
		logger.Error("écoute LPD impossible", "adresse", cfg.LPDAddr, "erreur", e)
		svc.Set("lpd", services.Status{Enabled: true, Addr: cfg.LPDAddr, Error: e.Error()})
	} else {
		if ta, ok := lpdLn.Addr().(*net.TCPAddr); ok {
			lpdPort = ta.Port
		}
		svc.Set("lpd", services.Status{Enabled: true, Listening: true, Addr: lpdLn.Addr().String()})
		logger.Info("LPD à l'écoute", "adresse", lpdLn.Addr().String())
		lpdSrv := lpd.NewServer(printers, jobs, cfg.DataDir, cfg.MaxJobSize, cfg.RawIdleTimeout, logger)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := lpdSrv.Serve(runCtx, lpdLn); e != nil {
				logger.Error("serveur LPD arrêté", "erreur", e)
				svc.Set("lpd", services.Status{Enabled: true, Addr: cfg.LPDAddr, Error: e.Error()})
			}
		}()
	}

	// Agent SNMP (v1/v2c, lecture seule) ; un échec d'écoute est signalé sans arrêter le reste.
	if cfg.SNMPAddr == "" {
		svc.Set("snmp", services.Status{})
	} else if snmpConn, e := net.ListenPacket("udp", cfg.SNMPAddr); e != nil {
		logger.Error("écoute SNMP impossible", "adresse", cfg.SNMPAddr, "erreur", e)
		svc.Set("snmp", services.Status{Enabled: true, Addr: cfg.SNMPAddr, Error: e.Error()})
	} else {
		svc.Set("snmp", services.Status{Enabled: true, Listening: true, Addr: snmpConn.LocalAddr().String()})
		logger.Info("SNMP à l'écoute", "adresse", snmpConn.LocalAddr().String())
		agent := snmp.NewAgent(printers, cfg.SNMPCommunity, logger)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := agent.Serve(runCtx, snmpConn); e != nil {
				logger.Error("agent SNMP arrêté", "erreur", e)
				svc.Set("snmp", services.Status{Enabled: true, Addr: cfg.SNMPAddr, Error: e.Error()})
			}
		}()
	}

	// Annonces mDNS / DNS-SD.
	if !cfg.MDNS {
		svc.Set("mdns", services.Status{})
	} else {
		uiPort := ""
		if _, p, e := net.SplitHostPort(cfg.UIAddr); e == nil {
			uiPort = p
		}
		adminURL := "http://" + net.JoinHostPort(cfg.MDNSHost+".local", uiPort)
		responder := mdns.NewResponder(cfg.MDNSHost, cfg.MDNSIface, logger)
		adv := mdns.NewAdvertiser(printers, bus, responder, mdns.Ports{IPP: ippPort, LPD: lpdPort}, adminURL, logger)
		adv.OnStatus = func(listening bool, errMsg string) {
			svc.Set("mdns", services.Status{Enabled: true, Listening: listening, Error: errMsg})
		}
		responder.OnFailure = func(err error) {
			svc.Set("mdns", services.Status{Enabled: true, Error: err.Error()})
		}
		svc.Set("mdns", services.Status{Enabled: true})
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = adv.Run(runCtx) // retire les annonces (goodbye) avant la fermeture du socket
			_ = responder.Close()
		}()
	}

	addr := ln.Addr().String()
	logger.Info("Printpit démarré",
		"version", version,
		"données", cfg.DataDir,
		"ihm", addr,
		"imprimantes", len(printers.List()),
	)
	if ready != nil {
		ready(addr)
	}

	var firstErr error
	select {
	case <-ctx.Done():
	case e := <-serveErr:
		if !errors.Is(e, http.ErrServerClosed) {
			firstErr = fmt.Errorf("serveur HTTP : %w", e)
		}
	case e := <-rawErr:
		if e != nil {
			firstErr = fmt.Errorf("listeners RAW : %w", e)
		}
	}

	logger.Info("arrêt en cours")
	cancelBase()
	shutCtx, cancelShut := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancelShut()
	if e := srv.Shutdown(shutCtx); e != nil && firstErr == nil {
		firstErr = fmt.Errorf("arrêt du serveur HTTP : %w", e)
	}
	if ippSrv != nil {
		if e := ippSrv.Shutdown(shutCtx); e != nil && firstErr == nil {
			firstErr = fmt.Errorf("arrêt du serveur IPP : %w", e)
		}
	}
	cancelRun()
	wg.Wait()
	return firstErr
}

// retentionLoop purge les anciens travaux au démarrage puis toutes les minutes.
func retentionLoop(ctx context.Context, st *store.Store, cfg config.Config, logger *slog.Logger) {
	purge := func() {
		n, err := st.Purge(ctx, cfg.MaxJobs, cfg.MaxAge, time.Now())
		if err != nil {
			if ctx.Err() == nil {
				logger.Error("échec de la purge de rétention", "erreur", err)
			}
			return
		}
		if n > 0 {
			logger.Info("travaux purgés par la rétention", "nombre", n)
		}
	}
	purge()
	t := time.NewTicker(purgeInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			purge()
		}
	}
}
