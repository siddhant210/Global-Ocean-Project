// Package app joins the invoice sources, the ledger mapping and Tally, and
// serves the local screen.
package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gol-tally-connector/internal/einvoice"
	"gol-tally-connector/internal/license"
	"gol-tally-connector/internal/tally"
)

type LicenseCheck func(key, machine string, now time.Time) (license.License, error)

type App struct {
	dir     string
	machine string
	check   LicenseCheck

	// work serialises everything that talks to Tally or a source, so two posts
	// of the same invoice can never overlap.
	work sync.Mutex

	mu       sync.Mutex // guards the fields below
	cfg      Config
	key      string
	invoices map[string]einvoice.Invoice
	status   map[string]Result
	choice   map[string]string // invoice number -> ledger, when a GSTIN has several
	ledgers  []tally.Ledger
	loaded   bool // ledgers were read for the current company
}

type Result struct {
	State   string `json:"state"` // posted, exists, failed, missing
	Message string `json:"message"`
}

type Line struct {
	einvoice.Item
	Ledger string `json:"ledger"`
}

// Plan is what would be posted for one invoice and what is stopping it.
type Plan struct {
	Invoice  einvoice.Invoice `json:"invoice"`
	DateText string           `json:"dateText"`
	Party    string           `json:"party"`
	Options  []string         `json:"options"` // ledgers sharing the GSTIN, when there are several
	Lines    []Line           `json:"lines"`
	Problems []string         `json:"problems"`
	NoParty  bool             `json:"noParty"`
	Result   *Result          `json:"result"`
}

func New(dir string, check LicenseCheck) (*App, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	cfg, err := loadConfig(dir)
	if err != nil {
		return nil, fmt.Errorf("config.json: %w", err)
	}
	machine, err := license.MachineID()
	if err != nil {
		return nil, fmt.Errorf("machine ID: %w", err)
	}
	key, err := os.ReadFile(filepath.Join(dir, "license.lic"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return &App{dir: dir, machine: machine, check: check, cfg: cfg, key: string(key),
		invoices: map[string]einvoice.Invoice{}, status: map[string]Result{}, choice: map[string]string{}}, nil
}

func (a *App) config() Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg
}

func (a *App) client() *tally.Client {
	c := a.config()
	return tally.New(c.TallyHost, c.TallyPort, c.Company)
}

func (a *App) license() (license.License, error) {
	a.mu.Lock()
	key := a.key
	a.mu.Unlock()
	return a.check(key, a.machine, time.Now())
}

// ---- sources ----

// add stores invoices for review. The latest copy of a number replaces the
// earlier one, and is flagged if it came from elsewhere and disagrees with it.
func (a *App) add(list []einvoice.Invoice) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, inv := range list {
		k := strings.ToUpper(inv.No)
		if old, ok := a.invoices[k]; ok && old.Source != inv.Source && (old.Total != inv.Total || old.Buyer.GSTIN != inv.Buyer.GSTIN) {
			inv.Problems = append(inv.Problems, fmt.Sprintf("Invoice number also in %s with a different party or total", old.Source))
		}
		a.invoices[k] = inv
	}
	return len(list)
}

// fetch reads the configured folder and API. It returns what it could read and
// a list of the things it could not.
func (a *App) fetch(ctx context.Context, from, to time.Time) (int, []string) {
	cfg, n, warn := a.config(), 0, []string{}
	if cfg.Folder == "" && cfg.APIURL == "" {
		return 0, []string{"Set the ENVOSYS JSON folder or the website API on the Settings tab first"}
	}
	if cfg.Folder != "" {
		files, err := os.ReadDir(cfg.Folder)
		if err != nil {
			warn = append(warn, "Folder: "+err.Error())
		}
		for _, f := range files {
			ext := strings.ToLower(filepath.Ext(f.Name()))
			if f.IsDir() || (ext != ".txt" && ext != ".json") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(cfg.Folder, f.Name()))
			var list []einvoice.Invoice
			if err == nil {
				list, err = einvoice.Parse(b, f.Name())
			}
			if err != nil {
				warn = append(warn, f.Name()+": "+err.Error())
				continue
			}
			keep := list[:0]
			for _, inv := range list {
				if inv.Date.IsZero() || (!inv.Date.Before(from) && !inv.Date.After(to)) {
					keep = append(keep, inv)
				}
			}
			n += a.add(keep)
		}
	}
	if cfg.APIURL != "" {
		list, err := fetchAPI(ctx, cfg, from, to)
		if err != nil {
			warn = append(warn, "Website: "+err.Error())
		}
		n += a.add(list)
	}
	return n, warn
}

func fetchAPI(ctx context.Context, cfg Config, from, to time.Time) ([]einvoice.Invoice, error) {
	u := strings.NewReplacer("{from}", from.Format("2006-01-02"), "{to}", to.Format("2006-01-02")).Replace(cfg.APIURL)
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, errors.New("the API address is not valid")
	}
	if cfg.APIHeader != "" {
		req.Header.Set(cfg.APIHeader, cfg.APISecret)
	}
	client := &http.Client{Timeout: 60 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // leave out the URL, which may carry a token
			err = ue.Err
		}
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("answered HTTP %d", res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 100<<20))
	if err != nil {
		return nil, err
	}
	return einvoice.Parse(b, "website")
}

// ---- planning ----

func norm(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

func (a *App) loadLedgers(ctx context.Context) error {
	cfg := a.config()
	if cfg.Company == "" {
		return errors.New("choose the Tally company on the Settings tab first")
	}
	l, err := a.client().Ledgers(ctx)
	if err != nil {
		return err
	}
	if len(l) == 0 {
		return errors.New("Tally returned no ledgers - is this company open?")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.Company == cfg.Company {
		a.ledgers, a.loaded = l, true
	}
	return nil
}

func (a *App) plans() []Plan {
	a.mu.Lock()
	defer a.mu.Unlock()
	names := map[string]string{}
	for _, l := range a.ledgers {
		names[norm(l.Name)] = l.Name
	}
	out := make([]Plan, 0, len(a.invoices))
	for _, inv := range a.invoices {
		out = append(out, a.plan(inv, names))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Invoice.Date.Equal(out[j].Invoice.Date) {
			return out[i].Invoice.Date.Before(out[j].Invoice.Date)
		}
		return out[i].Invoice.No < out[j].Invoice.No
	})
	return out
}

// plan must be called with mu held.
func (a *App) plan(inv einvoice.Invoice, names map[string]string) Plan {
	cfg := a.cfg
	p := Plan{Invoice: inv, DateText: inv.Date.Format("02-Jan-2006"), Options: []string{}, Lines: []Line{},
		Problems: append([]string{}, inv.Problems...)}
	bad := func(format string, v ...any) {
		s := fmt.Sprintf(format, v...)
		for _, x := range p.Problems {
			if x == s {
				return
			}
		}
		p.Problems = append(p.Problems, s)
	}
	if r, ok := a.status[strings.ToUpper(inv.No)]; ok {
		p.Result = &r
	}
	if cfg.StartDate != "" && inv.Date.Format("2006-01-02") < cfg.StartDate {
		bad("Dated before the start date on the Settings tab")
	}
	need := func(name, what string) {
		if name == "" {
			bad("No ledger set for %s", what)
		} else if a.loaded && names[norm(name)] == "" {
			bad("Ledger %q (%s) is not in Tally", name, what)
		}
	}
	for _, it := range inv.Items {
		l := cfg.salesLedger(it)
		p.Lines = append(p.Lines, Line{it, l})
		if l == "" {
			kind := "taxable"
			if !it.Taxable {
				kind = "non-taxable"
			}
			bad("No mapping for %s, SAC %s (%s)", it.Description, it.HSN, kind)
		} else {
			need(l, "sales")
		}
	}
	if inv.CGST > 0 {
		need(cfg.CGST, "CGST")
		need(cfg.SGST, "SGST")
	}
	if inv.IGST > 0 {
		need(cfg.IGST, "IGST")
	}
	if inv.RoundOff != 0 {
		need(cfg.RoundOff, "round off")
	}
	if !a.loaded {
		bad("Tally ledgers not loaded yet - press Refresh from Tally")
		return p
	}
	for _, l := range a.ledgers {
		if l.GSTIN != "" && l.GSTIN == inv.Buyer.GSTIN {
			p.Options = append(p.Options, l.Name)
		}
	}
	switch len(p.Options) {
	case 1:
		p.Party = p.Options[0]
	case 0:
		p.Party = names[norm(cfg.Parties[inv.Buyer.GSTIN])]
		if p.Party == "" {
			p.NoParty = true
			bad("Customer is not in Tally - pick a ledger or create it")
		}
	default:
		p.Party = a.choice[strings.ToUpper(inv.No)]
		if p.Party == "" {
			bad("%d Tally ledgers have GSTIN %s - pick one", len(p.Options), inv.Buyer.GSTIN)
		}
	}
	return p
}

func (a *App) findPlan(no string) (Plan, bool) {
	for _, p := range a.plans() {
		if strings.EqualFold(p.Invoice.No, no) {
			return p, true
		}
	}
	return Plan{}, false
}

// pickParty records which ledger to use for an invoice's customer.
func (a *App) pickParty(no, ledger string) error {
	p, ok := a.findPlan(no)
	if !ok {
		return errors.New("invoice not found")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	name := ""
	for _, l := range a.ledgers {
		if norm(l.Name) == norm(ledger) {
			name = l.Name
		}
	}
	if name == "" {
		return fmt.Errorf("ledger %q is not in Tally", ledger)
	}
	if len(p.Options) > 1 {
		a.choice[strings.ToUpper(no)] = name // several branches/ledgers: decide per invoice
		return nil
	}
	parties := map[string]string{p.Invoice.Buyer.GSTIN: name}
	for k, v := range a.cfg.Parties {
		if _, ok := parties[k]; !ok {
			parties[k] = v
		}
	}
	a.cfg.Parties = parties
	return saveConfig(a.dir, a.cfg)
}

func (a *App) createParty(ctx context.Context, p Plan) error {
	if !p.NoParty {
		return errors.New("this customer already has a ledger")
	}
	if len(p.Invoice.Problems) > 0 {
		return errors.New(p.Invoice.Problems[0])
	}
	lic, err := a.license()
	if err != nil {
		return err
	}
	if !lic.Covers(p.Invoice.SellerGSTIN) {
		return errors.New("licence does not cover seller " + p.Invoice.SellerGSTIN)
	}
	name := strings.Join(strings.Fields(p.Invoice.Buyer.Name), " ")
	if name == "" {
		return errors.New("customer has no name")
	}
	a.mu.Lock()
	for _, l := range a.ledgers {
		if norm(l.Name) == norm(name) {
			a.mu.Unlock()
			return fmt.Errorf("Tally already has a ledger named %q with GSTIN %q - pick it, or create a new one in Tally", l.Name, l.GSTIN)
		}
	}
	group := a.cfg.PartyGroup
	a.mu.Unlock()
	if err := a.client().CreateParty(ctx, name, group, p.Invoice); err != nil {
		return err
	}
	a.log(p.Invoice, "ledger created", name)
	if err := a.loadLedgers(ctx); err != nil {
		return err
	}
	return a.pickParty(p.Invoice.No, name)
}

// ---- posting ----

// post sends the given invoices (nil = every ready one). Each is looked up in
// Tally first; if that lookup fails, it is not posted. The local history is a
// second barrier, which only an explicit "post again" passes.
func (a *App) post(ctx context.Context, nos []string, again bool) (posted, failed int, err error) {
	lic, err := a.license()
	if err != nil {
		return 0, 0, err
	}
	if err := a.loadLedgers(ctx); err != nil {
		return 0, 0, err
	}
	want := map[string]bool{}
	for _, n := range nos {
		want[strings.ToUpper(n)] = true
	}
	cfg, client := a.config(), a.client()
	before := a.sentBefore()
	for _, p := range a.plans() {
		inv := p.Invoice
		if nos != nil && !want[strings.ToUpper(inv.No)] {
			continue
		}
		if nos == nil && p.Result != nil && p.Result.State != "failed" {
			continue
		}
		if ctx.Err() != nil {
			return posted, failed, ctx.Err()
		}
		if p.NoParty { // an earlier invoice in this run may have created it
			p, _ = a.findPlan(inv.No)
		}
		if cfg.AutoParty && p.NoParty {
			if err := a.createParty(ctx, p); err != nil {
				a.result(inv, "failed", "Creating the customer: "+err.Error())
				failed++
				continue
			}
			p, _ = a.findPlan(inv.No)
		}
		if len(p.Problems) > 0 {
			if nos != nil {
				a.result(inv, "failed", p.Problems[0])
				failed++
			}
			continue
		}
		if !lic.Covers(inv.SellerGSTIN) {
			a.result(inv, "failed", "Licence does not cover seller "+inv.SellerGSTIN)
			failed++
			continue
		}
		found, err := client.HasInvoice(ctx, inv.No, inv.Date)
		if err != nil {
			a.result(inv, "failed", "Duplicate check: "+err.Error())
			failed++
			continue
		}
		if found {
			a.result(inv, "exists", "Already in Tally, not posted again")
			continue
		}
		if t := before[strings.ToUpper(inv.No)]; t != "" && !again {
			a.result(inv, "missing", missingText(t))
			failed++
			continue
		}
		credits := []tally.Entry{}
		for _, l := range p.Lines {
			credits = append(credits, tally.Entry{Ledger: l.Ledger, Amount: l.Amount})
		}
		credits = append(credits, tally.Entry{Ledger: cfg.CGST, Amount: inv.CGST}, tally.Entry{Ledger: cfg.SGST, Amount: inv.SGST},
			tally.Entry{Ledger: cfg.IGST, Amount: inv.IGST}, tally.Entry{Ledger: cfg.RoundOff, Amount: inv.RoundOff})
		// Written down first: if the PC or connection dies now, it is not sent blindly again.
		if err := a.log(inv, "sending", "to "+p.Party); err != nil {
			return posted, failed, fmt.Errorf("stopped, history cannot be written: %w", err)
		}
		if err := client.CreateSales(ctx, cfg.VoucherType, p.Party, inv, credits); err != nil {
			failed++
			if errors.Is(err, tally.ErrUnknown) {
				a.result(inv, "missing", "Tally's answer was lost. Press Refresh from Tally to see whether it was posted. ("+err.Error()+")")
				a.stopAutoSync()
				return posted, failed, errors.New("stopped: " + inv.No + " may or may not be in Tally")
			}
			a.log(inv, "refused", err.Error())
			a.result(inv, "failed", err.Error())
			continue
		}
		posted++
		// Read it back: if Tally cannot find it now, the duplicate check would
		// miss it next time too, and the user has to know.
		if found, err := client.HasInvoice(ctx, inv.No, inv.Date); err != nil || !found {
			a.result(inv, "posted", "Tally accepted it, but it could not be found by number afterwards. Check this voucher in Tally before posting more.")
			a.stopAutoSync()
			return posted, failed, errors.New("stopped: " + inv.No + " was accepted but could not be read back from Tally")
		}
		a.result(inv, "posted", "Posted to "+p.Party)
	}
	return posted, failed, nil
}

// sentBefore gives, from the local history, when each invoice was last sent to
// this company, unless Tally then clearly refused it.
func (a *App) sentBefore() map[string]string {
	cfg, before := a.config(), map[string]string{}
	log := a.history(0)
	for i := len(log) - 1; i >= 0; i-- { // oldest first
		e := log[i]
		if e.State == "refused" && e.Company == cfg.Company {
			delete(before, strings.ToUpper(e.Invoice))
		}
		if (e.State == "sending" || e.State == "posted") && e.Company == cfg.Company {
			before[strings.ToUpper(e.Invoice)] = e.Time
		}
	}
	return before
}

// markExisting looks every loaded invoice up in Tally, so duplicates show
// before anyone presses Post.
func (a *App) markExisting(ctx context.Context) error {
	client, sent := a.client(), a.sentBefore()
	byYear := map[int][]einvoice.Invoice{}
	for _, p := range a.plans() {
		if len(p.Invoice.Problems) == 0 {
			d := p.Invoice.Date.AddDate(0, -3, 0) // April-March falls in one calendar year
			byYear[d.Year()] = append(byYear[d.Year()], p.Invoice)
		}
	}
	for _, list := range byYear {
		nos := []string{}
		for _, inv := range list {
			nos = append(nos, inv.No)
		}
		found, err := client.FindInvoices(ctx, nos, list[0].Date)
		if err != nil {
			return fmt.Errorf("duplicate check: %w", err)
		}
		a.mu.Lock()
		for _, no := range nos {
			k := strings.ToUpper(no)
			switch old := a.status[k].State; {
			case found[k] && old != "posted":
				a.status[k] = Result{"exists", "Already in Tally, will not be posted again"}
			case !found[k] && sent[k] != "":
				a.status[k] = Result{"missing", missingText(sent[k])}
			case !found[k] && old == "exists":
				delete(a.status, k)
			}
		}
		a.mu.Unlock()
	}
	return nil
}

func missingText(when string) string {
	return "Sent on " + when + " but not found in Tally now. If it is really not there, use Post again."
}

func (a *App) result(inv einvoice.Invoice, state, msg string) {
	a.mu.Lock()
	a.status[strings.ToUpper(inv.No)] = Result{state, msg}
	a.mu.Unlock()
	a.log(inv, state, msg)
}

// stopAutoSync turns unattended posting off until the user turns it on again.
func (a *App) stopAutoSync() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg.AutoSyncMinute = 0
	if err := saveConfig(a.dir, a.cfg); err != nil {
		fmt.Println("settings could not be saved:", err)
	}
}

type LogEntry struct {
	Company string `json:"company"`
	Time    string `json:"time"`
	Invoice string `json:"invoice"`
	Party   string `json:"party"`
	Total   string `json:"total"`
	State   string `json:"state"`
	Message string `json:"message"`
}

func (a *App) log(inv einvoice.Invoice, state, msg string) error {
	b, _ := json.Marshal(LogEntry{a.config().Company, time.Now().Format("2006-01-02 15:04:05"), inv.No, inv.Buyer.Name, inv.Total.String(), state, msg})
	f, err := os.OpenFile(filepath.Join(a.dir, "history.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.Write(append(b, '\n'))
		f.Close()
	}
	if err != nil {
		fmt.Println("history could not be written:", err)
	}
	return err
}

// history returns the latest entries, newest first; limit 0 means all.
func (a *App) history(limit int) []LogEntry {
	out := []LogEntry{}
	f, err := os.Open(filepath.Join(a.dir, "history.jsonl"))
	if err != nil {
		return out
	}
	defer f.Close()
	for s := bufio.NewScanner(f); s.Scan(); {
		var e LogEntry
		if json.Unmarshal(s.Bytes(), &e) == nil {
			out = append(out, e)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// AutoSync fetches and posts on the configured interval until ctx ends.
func (a *App) AutoSync(ctx context.Context) {
	last := time.Now()
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m := a.config().AutoSyncMinute
		if m <= 0 || time.Since(last) < time.Duration(m)*time.Minute {
			continue
		}
		a.work.Lock()
		today := dateOnly(time.Now())
		n, warn := a.fetch(ctx, today.AddDate(0, 0, -7), today)
		p, f, err := a.post(ctx, nil, false)
		a.work.Unlock()
		fmt.Printf("%s auto sync: %d read, %d posted, %d failed %v %v\n", time.Now().Format("15:04"), n, p, f, warn, err)
		last = time.Now()
	}
}

func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}
