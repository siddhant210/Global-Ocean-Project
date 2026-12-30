// Package einvoice reads the e-invoice JSON that ENVOSYS produces and turns it
// into a checked Invoice. The GSP credentials in that JSON (CDKey, EInvPassword,
// EFPassword...) are deliberately never decoded.
package einvoice

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Paise is an amount of money in 1/100 rupee.
type Paise int64

func (p Paise) String() string {
	sign := ""
	if p < 0 {
		sign, p = "-", -p
	}
	return fmt.Sprintf("%s%d.%02d", sign, p/100, p%100)
}

func (p Paise) MarshalJSON() ([]byte, error) { return json.Marshal(p.String()) }

var amountRe = regexp.MustCompile(`^(-?)(\d{1,13})(?:\.(\d*))?$`)

// ParsePaise parses a decimal exactly, rounding half up at the third decimal.
func ParsePaise(s string) (Paise, error) {
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", "")
	if s == "" {
		return 0, nil
	}
	m := amountRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("%q is not an amount", s)
	}
	rupees, _ := strconv.ParseInt(m[2], 10, 64)
	frac := (m[3] + "000")[:3]
	f, _ := strconv.ParseInt(frac, 10, 64)
	v := rupees*100 + (f+5)/10
	if m[1] == "-" {
		v = -v
	}
	return Paise(v), nil
}

// text accepts a JSON string, number or null: ENVOSYS sends numbers as strings.
type text string

func (t *text) UnmarshalJSON(b []byte) error {
	if bytes.Equal(b, []byte("null")) {
		*t = ""
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*t = text(strings.TrimSpace(s))
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return errors.New("expected text or a number")
	}
	*t = text(n.String())
	return nil
}

type rawParty struct {
	Gstin, LglNm, TrdNm, Pos, Addr1, Addr2, Loc, Pin, Stcd text
}

type raw struct {
	TranDtls   struct{ SupTyp, RegRev text }
	DocDtls    struct{ Typ, No, Dt text }
	SellerDtls rawParty
	BuyerDtls  rawParty
	ItemList   []struct {
		PrdDesc, HsnCd, AssAmt, GstRt text
	}
	ValDtls struct {
		AssVal, CgstVal, SgstVal, IgstVal, CesVal, StCesVal, Discount, OthChrg, TotInvVal text
	}
	// Optional block, not in today's file. See README "What to ask Dyne for".
	TallyDtls struct{ JobNo, HblNo, Irn, AckNo, AckDt text }
}

type Party struct {
	GSTIN     string   `json:"gstin"`
	Name      string   `json:"name"`
	Address   []string `json:"address"`
	City      string   `json:"city"`
	Pin       string   `json:"pin"`
	StateCode string   `json:"stateCode"`
}

type Item struct {
	Description string `json:"description"`
	HSN         string `json:"hsn"`
	Amount      Paise  `json:"amount"`
	Rate        string `json:"rate"`
	Taxable     bool   `json:"taxable"`
}

type Invoice struct {
	No          string    `json:"no"`
	Date        time.Time `json:"date"`
	Type        string    `json:"type"`
	SellerGSTIN string    `json:"sellerGstin"`
	Buyer       Party     `json:"buyer"`
	POS         string    `json:"pos"`
	Items       []Item    `json:"items"`
	Taxable     Paise     `json:"taxable"`
	CGST        Paise     `json:"cgst"`
	SGST        Paise     `json:"sgst"`
	IGST        Paise     `json:"igst"`
	RoundOff    Paise     `json:"roundOff"`
	Total       Paise     `json:"total"`
	JobNo       string    `json:"jobNo"`
	HBLNo       string    `json:"hblNo"`
	IRN         string    `json:"irn"`
	AckNo       string    `json:"ackNo"`
	AckDate     string    `json:"ackDate"`
	Source      string    `json:"source"`
	// Problems found in the document itself. An invoice with any is never posted.
	Problems []string `json:"problems"`
}

var (
	docNoRe = regexp.MustCompile(`^[A-Za-z0-9/-]{1,16}$`)
	gstinRe = regexp.MustCompile(`^\d{2}[A-Z]{5}\d{4}[A-Z][0-9A-Z]{3}$`)
)

// maxRoundOff is the largest difference accepted as rounding.
const maxRoundOff Paise = 200

// Parse reads one invoice, an array of them, or an object wrapping an array.
func Parse(data []byte, source string) ([]Invoice, error) {
	data = bytes.TrimSpace(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))
	if len(data) == 0 {
		return nil, errors.New("empty")
	}
	if data[0] == '[' {
		var list []json.RawMessage
		if err := json.Unmarshal(data, &list); err != nil {
			return nil, err
		}
		var out []Invoice
		for i, one := range list {
			inv, err := parseOne(one, source)
			if err != nil {
				return nil, fmt.Errorf("record %d: %w", i+1, err)
			}
			out = append(out, inv)
		}
		return out, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, err
	}
	for k, v := range obj {
		if strings.EqualFold(k, "DocDtls") {
			inv, err := parseOne(data, source)
			return []Invoice{inv}, err
		}
		if (strings.EqualFold(k, "data") || strings.EqualFold(k, "invoices")) && len(v) > 0 && v[0] == '[' {
			return Parse(v, source)
		}
	}
	return nil, errors.New("no invoice found (DocDtls is missing)")
}

func parseOne(data []byte, source string) (Invoice, error) {
	var r raw
	if err := json.Unmarshal(data, &r); err != nil {
		return Invoice{}, err
	}
	inv := Invoice{
		No: string(r.DocDtls.No), Type: strings.ToUpper(string(r.DocDtls.Typ)),
		SellerGSTIN: strings.ToUpper(string(r.SellerDtls.Gstin)),
		POS:         stateCode(string(r.BuyerDtls.Pos)),
		JobNo:       string(r.TallyDtls.JobNo), HBLNo: string(r.TallyDtls.HblNo), IRN: string(r.TallyDtls.Irn),
		AckNo: string(r.TallyDtls.AckNo), AckDate: string(r.TallyDtls.AckDt),
		Source: source, Problems: []string{},
	}
	bad := func(format string, a ...any) { inv.Problems = append(inv.Problems, fmt.Sprintf(format, a...)) }
	amt := func(name string, t text) Paise {
		v, err := ParsePaise(string(t))
		if err != nil {
			bad("%s: %v", name, err)
		}
		return v
	}

	if !docNoRe.MatchString(inv.No) {
		bad("Invoice number %q is not valid (max 16 letters, digits, / or -)", inv.No)
	}
	var err error
	if inv.Date, err = time.Parse("02/01/2006", string(r.DocDtls.Dt)); err != nil {
		bad("Invoice date %q is not dd/mm/yyyy", r.DocDtls.Dt)
	}
	if inv.Type != "INV" {
		bad("Document type %q is not supported yet, only INV", inv.Type)
	}
	if s := strings.ToUpper(string(r.TranDtls.SupTyp)); s != "B2B" {
		bad("Supply type %q is not supported yet, only B2B", s)
	}
	if strings.EqualFold(string(r.TranDtls.RegRev), "Y") {
		bad("Reverse charge invoices are not supported yet")
	}

	b := r.BuyerDtls
	inv.Buyer = Party{GSTIN: strings.ToUpper(string(b.Gstin)), Name: string(b.TrdNm), City: string(b.Loc),
		Pin: string(b.Pin), StateCode: stateCode(string(b.Stcd)), Address: []string{}}
	if inv.Buyer.Name == "" {
		inv.Buyer.Name = string(b.LglNm)
	}
	for _, a := range []text{b.Addr1, b.Addr2} {
		if a != "" {
			inv.Buyer.Address = append(inv.Buyer.Address, string(a))
		}
	}
	if !gstinRe.MatchString(inv.Buyer.GSTIN) {
		bad("Buyer GSTIN %q is not valid", inv.Buyer.GSTIN)
	}
	if !gstinRe.MatchString(inv.SellerGSTIN) {
		bad("Seller GSTIN %q is not valid", inv.SellerGSTIN)
	}
	if StateName(inv.POS) == "" {
		bad("Place of supply %q is not a known state code", inv.POS)
	}

	var sum Paise
	for i, it := range r.ItemList {
		item := Item{Description: string(it.PrdDesc), HSN: string(it.HsnCd), Rate: string(it.GstRt),
			Amount: amt(fmt.Sprintf("Item %d amount", i+1), it.AssAmt)}
		item.Taxable = amt(fmt.Sprintf("Item %d GST rate", i+1), it.GstRt) > 0
		if item.Amount <= 0 {
			bad("Item %d (%s) has no positive amount", i+1, item.Description)
		}
		sum += item.Amount
		inv.Items = append(inv.Items, item)
	}
	if len(inv.Items) == 0 {
		bad("Invoice has no items")
	}

	v := r.ValDtls
	inv.Taxable = amt("AssVal", v.AssVal)
	inv.CGST, inv.SGST, inv.IGST = amt("CgstVal", v.CgstVal), amt("SgstVal", v.SgstVal), amt("IgstVal", v.IgstVal)
	inv.Total = amt("TotInvVal", v.TotInvVal)
	for _, x := range []struct {
		n string
		t text
	}{{"Cess", v.CesVal}, {"State cess", v.StCesVal}, {"Invoice discount", v.Discount}, {"Other charges", v.OthChrg}} {
		if amt(x.n, x.t) != 0 {
			bad("%s is not supported yet", x.n)
		}
	}
	if inv.CGST < 0 || inv.SGST < 0 || inv.IGST < 0 || inv.Total <= 0 {
		bad("Tax or total amount is not valid")
	}
	if inv.IGST > 0 && (inv.CGST > 0 || inv.SGST > 0) {
		bad("Invoice has both IGST and CGST/SGST")
	}
	if inv.CGST != inv.SGST {
		bad("CGST %s and SGST %s differ", inv.CGST, inv.SGST)
	}
	if d := sum - inv.Taxable; d > maxRoundOff || d < -maxRoundOff {
		bad("Items add up to %s but the taxable value is %s", sum, inv.Taxable)
	}
	inv.RoundOff = inv.Total - (sum + inv.CGST + inv.SGST + inv.IGST)
	if inv.RoundOff > maxRoundOff || inv.RoundOff < -maxRoundOff {
		bad("Items + GST = %s but the invoice total is %s", inv.Total-inv.RoundOff, inv.Total)
	}
	return inv, nil
}

func stateCode(s string) string {
	if len(s) == 1 {
		return "0" + s
	}
	return s
}

// StateName gives Tally's name for a GST state code, or "".
func StateName(code string) string { return states[code] }

var states = map[string]string{
	"01": "Jammu & Kashmir", "02": "Himachal Pradesh", "03": "Punjab", "04": "Chandigarh", "05": "Uttarakhand",
	"06": "Haryana", "07": "Delhi", "08": "Rajasthan", "09": "Uttar Pradesh", "10": "Bihar", "11": "Sikkim",
	"12": "Arunachal Pradesh", "13": "Nagaland", "14": "Manipur", "15": "Mizoram", "16": "Tripura",
	"17": "Meghalaya", "18": "Assam", "19": "West Bengal", "20": "Jharkhand", "21": "Odisha",
	"22": "Chhattisgarh", "23": "Madhya Pradesh", "24": "Gujarat",
	"26": "Dadra & Nagar Haveli and Daman & Diu", "27": "Maharashtra", "29": "Karnataka", "30": "Goa",
	"31": "Lakshadweep", "32": "Kerala", "33": "Tamil Nadu", "34": "Puducherry",
	"35": "Andaman & Nicobar Islands", "36": "Telangana", "37": "Andhra Pradesh", "38": "Ladakh",
}
