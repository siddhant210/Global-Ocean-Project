package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"gol-tally-connector/internal/einvoice"
)

// Rule sends an item to a sales ledger. The first matching rule wins.
type Rule struct {
	HSN     string `json:"hsn"`     // empty = any
	Keyword string `json:"keyword"` // in the description; empty = any
	Taxable bool   `json:"taxable"` // GST rate above 0
	Ledger  string `json:"ledger"`
}

type Config struct {
	TallyHost   string `json:"tallyHost"`
	TallyPort   int    `json:"tallyPort"`
	Company     string `json:"company"`
	VoucherType string `json:"voucherType"`
	PartyGroup  string `json:"partyGroup"`
	AutoParty   bool   `json:"autoParty"`
	CGST        string `json:"cgst"`
	SGST        string `json:"sgst"`
	IGST        string `json:"igst"`
	RoundOff    string `json:"roundOff"`
	Rules       []Rule `json:"rules"`

	Folder         string `json:"folder"`
	APIURL         string `json:"apiUrl"` // {from} and {to} become yyyy-mm-dd
	APIHeader      string `json:"apiHeader"`
	APISecret      string `json:"apiSecret"`
	StartDate      string `json:"startDate"` // yyyy-mm-dd; older invoices are never posted
	AutoSyncMinute int    `json:"autoSyncMinutes"`

	// Parties remembers a hand-picked ledger for a GSTIN that Tally does not know.
	Parties map[string]string `json:"parties"`
}

// defaultConfig uses the ledger names found in the client's Tally data.
func defaultConfig() Config {
	return Config{
		TallyHost: "localhost", TallyPort: 9000, VoucherType: "Sales", PartyGroup: "Sundry Debtors",
		CGST: "OUTPUT CGST", SGST: "OUTPUT SGST", IGST: "OUTPUT IGST", RoundOff: "Rounding Off",
		Rules: []Rule{
			{Keyword: "DETENTION", Taxable: true, Ledger: "DETENTION TAXABLE SALES(996759)"},
			{Keyword: "ENDORSEMENT", Taxable: true, Ledger: "ENDORSEMENT CHARGES"},
			{HSN: "996521", Taxable: true, Ledger: "OCEAN FREIGHT SALES TAXABLE 996521"},
			{HSN: "996712", Taxable: true, Ledger: "AGENCY SALES - TAXABLE"},
			{HSN: "996511", Taxable: true, Ledger: "TRANSPORTATION CHARGES @ 18 %(996511)"},
			{HSN: "996711", Taxable: true, Ledger: "CFS TAXABLE SALES ( 996711 )"},
			{HSN: "997135", Taxable: true, Ledger: "INSURANCE CHARGES SALES TAXABLE(996759)"},
			{HSN: "996759", Taxable: true, Ledger: "LOCAL TAXABLE SALES (996759)"},
		},
		Parties: map[string]string{},
	}
}

func (c Config) salesLedger(it einvoice.Item) string {
	for _, r := range c.Rules {
		if r.Taxable == it.Taxable && (r.HSN == "" || r.HSN == it.HSN) &&
			(r.Keyword == "" || strings.Contains(strings.ToUpper(it.Description), strings.ToUpper(r.Keyword))) {
			return r.Ledger
		}
	}
	return ""
}

func loadConfig(dir string) (Config, error) {
	c := defaultConfig()
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	c.Rules = nil
	if err := json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	if c.Parties == nil {
		c.Parties = map[string]string{}
	}
	return c, nil
}

// writeFile replaces a file in one step, so a crash cannot leave half of it.
func writeFile(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func saveConfig(dir string, c Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(dir, "config.json"), b)
}
