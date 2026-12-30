package app

import (
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"gol-tally-connector/internal/einvoice"
	"gol-tally-connector/internal/tally"
)

//go:embed ui
var ui embed.FS

// Handler serves the screen. addr is the only host:port it answers to, which
// stops other websites open in the browser from driving it.
func (a *App) Handler(addr string, quit func()) http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(ui, "ui")
	mux.Handle("GET /", http.FileServerFS(static))

	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) { reply(w, a.state(), nil) })
	mux.HandleFunc("GET /api/history", func(w http.ResponseWriter, r *http.Request) { reply(w, a.history(500), nil) })

	// Everything below changes something or talks to Tally: one at a time.
	do := func(path string, f func(r *http.Request) (any, error)) {
		mux.HandleFunc("POST /api/"+path, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 50<<20)
			a.work.Lock()
			defer a.work.Unlock()
			v, err := f(r)
			reply(w, v, err)
		})
	}

	do("companies", func(r *http.Request) (any, error) {
		var in struct {
			Host string
			Port int
		}
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if err := checkTally(in.Host, in.Port); err != nil {
			return nil, err
		}
		return tally.New(in.Host, in.Port, "").Companies(r.Context())
	})
	do("ledgers", func(r *http.Request) (any, error) {
		if err := a.loadLedgers(r.Context()); err != nil {
			return nil, err
		}
		return nil, a.markExisting(r.Context())
	})
	do("fetch", func(r *http.Request) (any, error) {
		var in struct{ From, To string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		from, err1 := time.Parse("2006-01-02", in.From)
		to, err2 := time.Parse("2006-01-02", in.To)
		if err1 != nil || err2 != nil || to.Before(from) {
			return nil, errors.New("choose a valid from and to date")
		}
		n, warn := a.fetch(r.Context(), from, to)
		return map[string]any{"read": n, "warnings": warn}, nil
	})
	do("upload", func(r *http.Request) (any, error) {
		var in struct{ Name, Content string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		list, err := einvoice.Parse([]byte(in.Content), filepath.Base(in.Name))
		if err != nil {
			return nil, err
		}
		return a.add(list), nil
	})
	do("party", func(r *http.Request) (any, error) {
		var in struct {
			Invoice, Ledger string
			Create          bool
		}
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if !in.Create {
			return nil, a.pickParty(in.Invoice, in.Ledger)
		}
		p, ok := a.findPlan(in.Invoice)
		if !ok {
			return nil, errors.New("invoice not found")
		}
		return nil, a.createParty(r.Context(), p)
	})
	do("post", func(r *http.Request) (any, error) {
		var in struct {
			Invoices []string
			Again    bool // post even though the history says it was posted before
		}
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if len(in.Invoices) == 0 {
			return nil, errors.New("select at least one invoice")
		}
		posted, failed, err := a.post(r.Context(), in.Invoices, in.Again)
		return map[string]int{"posted": posted, "failed": failed}, err
	})
	do("license", func(r *http.Request) (any, error) {
		var in struct{ Key string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if _, err := a.check(in.Key, a.machine, time.Now()); err != nil {
			return nil, err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.key = in.Key
		return nil, writeFile(filepath.Join(a.dir, "license.lic"), []byte(in.Key))
	})
	do("config", func(r *http.Request) (any, error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		in := a.cfg
		old := a.cfg
		in.APISecret, in.Rules = "", nil
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if err := checkTally(in.TallyHost, in.TallyPort); err != nil {
			return nil, err
		}
		if in.APISecret == "" { // the screen never receives it, so blank means unchanged
			in.APISecret = old.APISecret
		}
		if in.APIURL != "" && !strings.HasPrefix(in.APIURL, "http://") && !strings.HasPrefix(in.APIURL, "https://") {
			return nil, errors.New("the API address must start with http:// or https://")
		}
		if in.AutoSyncMinute < 0 {
			return nil, errors.New("auto sync minutes cannot be negative")
		}
		if in.StartDate != "" {
			if _, err := time.Parse("2006-01-02", in.StartDate); err != nil {
				return nil, errors.New("start date is not valid")
			}
		}
		in.Parties = old.Parties
		if err := saveConfig(a.dir, in); err != nil {
			return nil, err
		}
		if in.Company != old.Company || in.TallyHost != old.TallyHost || in.TallyPort != old.TallyPort {
			a.ledgers, a.loaded = nil, false
			a.status, a.choice = map[string]Result{}, map[string]string{}
		}
		a.cfg = in
		return nil, nil
	})
	do("quit", func(r *http.Request) (any, error) {
		time.AfterFunc(300*time.Millisecond, quit)
		return nil, nil
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != addr {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method == "POST" && (r.Header.Get("Origin") != "http://"+addr || r.Header.Get("Content-Type") != "application/json") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func checkTally(host string, port int) error {
	if host == "" || strings.ContainsAny(host, "/:@ ?#") {
		return errors.New("Tally computer must be a name or IP address, for example localhost")
	}
	if port < 1 || port > 65535 {
		return errors.New("Tally port must be between 1 and 65535")
	}
	return nil
}

func (a *App) state() any {
	lic, err := a.license()
	licErr := ""
	if err != nil {
		licErr = err.Error()
	}
	plans, cfg := a.plans(), a.config()
	hasSecret := cfg.APISecret != ""
	cfg.APISecret = ""
	a.mu.Lock()
	defer a.mu.Unlock()
	names := []string{}
	for _, l := range a.ledgers {
		names = append(names, l.Name)
	}
	return map[string]any{"plans": plans, "config": cfg, "hasSecret": hasSecret, "ledgers": names,
		"machine": a.machine, "license": lic, "licenseError": licErr}
}

func body(r *http.Request, v any) error {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		v = map[string]string{"error": err.Error()}
	}
	json.NewEncoder(w).Encode(v)
}
