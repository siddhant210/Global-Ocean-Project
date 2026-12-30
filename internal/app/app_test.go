package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gol-tally-connector/internal/einvoice"
	"gol-tally-connector/internal/license"
	"gol-tally-connector/internal/tally/tallytest"
)

var ctx = context.Background()

func setup(t *testing.T) (*App, *tallytest.Server, string) {
	t.Helper()
	fake := tallytest.Demo()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	ok := func(string, string, time.Time) (license.License, error) {
		return license.License{PAN: "AAAAA0000A"}, nil
	}
	a, err := New(t.TempDir(), ok)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(srv.URL)
	a.cfg.TallyHost = u.Hostname()
	a.cfg.TallyPort, _ = strconv.Atoi(u.Port())
	a.cfg.Company = fake.Company
	b, err := os.ReadFile("../../testdata/invoice.json")
	if err != nil {
		t.Fatal(err)
	}
	return a, fake, string(b)
}

func load(t *testing.T, a *App, json, source string) {
	t.Helper()
	l, err := einvoice.Parse([]byte(json), source)
	if err != nil {
		t.Fatal(err)
	}
	a.add(l)
}

func TestPostOnceAndBalanced(t *testing.T) {
	a, fake, js := setup(t)
	a.cfg.AutoParty = true
	load(t, a, js, "a")
	load(t, a, strings.Replace(js, "TESTINV001", "TESTINV002", 1), "b") // same new customer
	if p, f, err := a.post(ctx, nil, false); p != 2 || f != 0 || err != nil {
		t.Fatal(p, f, err, a.status)
	}
	v := fake.Vouchers[0]
	sum, got := einvoice.Paise(0), map[string]string{}
	for _, e := range v.Entries {
		n, _ := einvoice.ParsePaise(e.Amount)
		sum += n
		got[e.Name] += e.Debit + e.Amount + " "
	}
	if sum != 0 || got["BUYER & SONS LIMITED"] != "Yes-4130.00 " || got["OUTPUT IGST"] != "No630.00 " ||
		got["LOCAL TAXABLE SALES (996759)"] != "No1000.00 No2500.00 " || v.Date != "20261229" || v.POS != "Gujarat" {
		t.Fatalf("%+v", v)
	}
	// Explicitly asking again must not duplicate it.
	if p, _, _ := a.post(ctx, []string{"TESTINV001"}, false); p != 0 || len(fake.Vouchers) != 2 || a.status["TESTINV001"].State != "exists" {
		t.Fatal(p, a.status)
	}
	// Deleted in Tally: blocked by history, then allowed on request.
	fake.Vouchers = nil
	if p, _, _ := a.post(ctx, []string{"TESTINV001"}, false); p != 0 || a.status["TESTINV001"].State != "missing" {
		t.Fatal(p, a.status)
	}
	if p, _, err := a.post(ctx, []string{"TESTINV001"}, true); p != 1 || err != nil {
		t.Fatal(p, err)
	}
}

func TestLostAnswerIsNotSentTwice(t *testing.T) {
	a, fake, js := setup(t)
	a.cfg.AutoParty = true
	load(t, a, js, "a")
	if err := a.loadLedgers(ctx); err != nil {
		t.Fatal(err)
	}
	p := a.plans()[0]
	if err := a.createParty(ctx, p); err != nil {
		t.Fatal(err)
	}
	fake.Drop = true
	if _, _, err := a.post(ctx, nil, false); err == nil || len(fake.Vouchers) != 1 {
		t.Fatal(err, len(fake.Vouchers))
	}
	// Even if Tally's lookup misses it and the program restarts, it is not re-sent.
	fake.Drop, fake.Forget = false, true
	b, err := New(a.dir, a.check)
	if err != nil {
		t.Fatal(err)
	}
	b.cfg = a.cfg
	load(t, b, js, "a")
	if p, _, _ := b.post(ctx, nil, false); p != 0 || len(fake.Vouchers) != 1 {
		t.Fatal("sent twice")
	}
	fake.Forget = false
	if err := b.markExisting(ctx); err != nil || b.status["TESTINV001"].State != "exists" {
		t.Fatal(err, b.status)
	}
	if v := fake.Vouchers[0]; v.Number != "TESTINV001" || v.Reference != "TESTINV001" || v.RemoteID != "GOL-27AAAAA0000A1Z5-TESTINV001" {
		t.Fatalf("%+v", v)
	}
}

func TestRefusedInvoiceCanBeRetried(t *testing.T) {
	a, fake, js := setup(t)
	a.cfg.AutoParty = true
	load(t, a, js, "a")
	inv := a.plans()[0].Invoice
	a.log(inv, "sending", "")
	a.log(inv, "refused", "")
	if p, _, _ := a.post(ctx, nil, false); p != 1 || len(fake.Vouchers) != 1 {
		t.Fatal(a.status)
	}
}

func TestStopsWhenReadBackFails(t *testing.T) {
	a, fake, js := setup(t)
	a.cfg.AutoParty, a.cfg.AutoSyncMinute, fake.Forget = true, 10, true
	load(t, a, js, "a")
	load(t, a, strings.Replace(js, "TESTINV001", "TESTINV002", 1), "b")
	if p, _, err := a.post(ctx, nil, false); p != 1 || err == nil || a.cfg.AutoSyncMinute != 0 {
		t.Fatal(p, err, a.cfg.AutoSyncMinute)
	}
}

func TestBlocks(t *testing.T) {
	for name, c := range map[string]struct{ old, new, want string }{
		"total":       {`"TotInvVal":"4130.0"`, `"TotInvVal":"4200.0"`, "invoice total"},
		"credit note": {`"Typ":"INV"`, `"Typ":"CRN"`, "not supported"},
		"non-taxable": {`"AssAmt":"2500.0","GstRt":"18.0"`, `"AssAmt":"2500.0","GstRt":"0"`, "No mapping"},
		"sac":         {`"HsnCd":"996759","AssAmt":"1000.0"`, `"HsnCd":"111111","AssAmt":"1000.0"`, "No mapping"},
		"bad amount":  {`"IgstVal":"630.0"`, `"IgstVal":"6x"`, "not an amount"},
		"customer":    {"", "", "not in Tally"},
	} {
		a, fake, js := setup(t)
		load(t, a, strings.Replace(js, c.old, c.new, 1), "a")
		if p, f, _ := a.post(ctx, []string{"TESTINV001"}, false); p != 0 || f != 1 || len(fake.Vouchers) != 0 {
			t.Error(name, p, f)
		}
		if s := strings.Join(a.plans()[0].Problems, ";"); !strings.Contains(s, c.want) {
			t.Error(name, s)
		}
	}
}

func TestSeveralLedgersForOneGSTIN(t *testing.T) {
	a, fake, js := setup(t)
	fake.Ledgers = append(fake.Ledgers, tallytest.Ledger{Name: "Buyer - Import", GSTIN: "24BBBBB1111B1Z5"}, tallytest.Ledger{Name: "Buyer - Export", GSTIN: "24BBBBB1111B1Z5"})
	load(t, a, js, "a")
	if p, _, _ := a.post(ctx, []string{"TESTINV001"}, false); p != 0 {
		t.Fatal("guessed a ledger")
	}
	if err := a.pickParty("TESTINV001", "Buyer - Export"); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := a.post(ctx, []string{"TESTINV001"}, false); p != 1 || fake.Vouchers[0].Entries[0].Name != "Buyer - Export" {
		t.Fatal(a.status)
	}
}

func TestFetchFolderAndAPI(t *testing.T) {
	a, _, js := setup(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "EInvoice_1.txt"), []byte(js), 0o600)
	os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{"), 0o600)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("from") != "2026-12-01" || r.Header.Get("X-Key") != "k" {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(`{"data":[` + strings.Replace(js, "TESTINV001", "TESTINV009", 1) + `]}`))
	}))
	defer api.Close()
	a.cfg.Folder, a.cfg.APIURL, a.cfg.APIHeader, a.cfg.APISecret = dir, api.URL+"/?from={from}&to={to}", "X-Key", "k"
	day := func(s string) time.Time { d, _ := time.Parse("2006-01-02", s); return d }
	n, warn := a.fetch(ctx, day("2026-12-01"), day("2026-12-31"))
	if n != 2 || len(warn) != 1 || !strings.Contains(warn[0], "broken.json") {
		t.Fatal(n, warn)
	}
}

func TestOnlyOwnPageMayPost(t *testing.T) {
	a, _, _ := setup(t)
	h := a.Handler("127.0.0.1:8765", func() {})
	for _, c := range []struct {
		host, origin string
		want         int
	}{{"127.0.0.1:8765", "http://127.0.0.1:8765", 200}, {"127.0.0.1:8765", "http://evil.example", 403}, {"evil.example", "http://evil.example", 403}} {
		r := httptest.NewRequest("POST", "/api/ledgers", strings.NewReader("{}"))
		r.Host = c.host
		r.Header.Set("Origin", c.origin)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Error(c, w.Code, w.Body)
		}
	}
}
