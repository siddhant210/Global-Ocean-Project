// Package tally talks to TallyPrime's XML server.
package tally

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"gol-tally-connector/internal/einvoice"
)

type Client struct {
	URL     string // http://localhost:9000
	Company string
	HTTP    *http.Client
}

func New(host string, port int, company string) *Client {
	return &Client{URL: fmt.Sprintf("http://%s:%d", host, port), Company: company,
		HTTP: &http.Client{Timeout: 60 * time.Second}}
}

type Ledger struct {
	Name   string `json:"name"`
	Parent string `json:"parent"`
	GSTIN  string `json:"gstin"`
}

// Esc escapes text for XML.
func Esc(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (c *Client) post(ctx context.Context, body string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", c.URL, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "text/xml; charset=utf-8")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach Tally at %s - is it open, with the port enabled? (%w)", c.URL, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 200<<20))
	if err != nil {
		return nil, fmt.Errorf("reading Tally's answer: %w", err)
	}
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("Tally answered HTTP %d", res.StatusCode)
	}
	return clean(b), nil
}

var charRef = regexp.MustCompile(`&#(x[0-9A-Fa-f]+|\d+);`)

// clean makes Tally's output parseable: it can be UTF-16 and contains
// references such as &#4; that are illegal in XML.
func clean(b []byte) []byte {
	if len(b) > 1 && b[0] == 0xff && b[1] == 0xfe {
		u := make([]uint16, 0, len(b)/2)
		for i := 2; i+1 < len(b); i += 2 {
			u = append(u, binary.LittleEndian.Uint16(b[i:]))
		}
		b = []byte(string(utf16.Decode(u)))
	}
	b = charRef.ReplaceAllFunc(b, func(m []byte) []byte {
		s, base := string(m[2:len(m)-1]), 10
		if s[0] == 'x' {
			s, base = s[1:], 16
		}
		n, err := strconv.ParseUint(s, base, 32)
		if err != nil || (n < 32 && n != 9 && n != 10 && n != 13) {
			return nil
		}
		return m
	})
	return bytes.Map(func(r rune) rune {
		if r < 32 && r != 9 && r != 10 && r != 13 {
			return -1
		}
		return r
	}, b)
}

func decoder(b []byte) *xml.Decoder {
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = false
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	return d
}

// object is one element of a collection: its NAME attribute and every
// descendant's text by tag name.
type object struct {
	name   string
	fields map[string][]string
}

func (o object) first(tag string) string {
	for _, v := range o.fields[tag] {
		if v != "" {
			return v
		}
	}
	return ""
}

func (c *Client) collection(ctx context.Context, typ, fetch, filter, vars string) ([]object, error) {
	company, filterRef, formula := "", "", ""
	if c.Company != "" {
		company = "<SVCURRENTCOMPANY>" + Esc(c.Company) + "</SVCURRENTCOMPANY>"
	}
	if filter != "" {
		filterRef = "<FILTER>GOLFilter</FILTER>"
		formula = `<SYSTEM TYPE="Formulae" NAME="GOLFilter">` + Esc(filter) + `</SYSTEM>`
	}
	b, err := c.post(ctx, `<ENVELOPE><HEADER><VERSION>1</VERSION><TALLYREQUEST>Export</TALLYREQUEST><TYPE>Collection</TYPE><ID>GOLCollection</ID></HEADER>`+
		`<BODY><DESC><STATICVARIABLES><SVEXPORTFORMAT>$$SysName:XML</SVEXPORTFORMAT>`+company+vars+`</STATICVARIABLES>`+
		`<TDL><TDLMESSAGE><COLLECTION NAME="GOLCollection" ISMODIFY="No"><TYPE>`+typ+`</TYPE><FETCH>`+fetch+`</FETCH>`+filterRef+
		`</COLLECTION>`+formula+`</TDLMESSAGE></TDL></DESC></BODY></ENVELOPE>`)
	if err != nil {
		return nil, err
	}
	return parseCollection(b, strings.ToUpper(typ))
}

func parseCollection(b []byte, tag string) ([]object, error) {
	d := decoder(b)
	var out []object
	var path []string
	var cur *object
	depth, seen, lineErr := 0, false, ""
	for {
		t, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("cannot read Tally's answer: %w", err)
		}
		switch t := t.(type) {
		case xml.StartElement:
			n := strings.ToUpper(t.Name.Local)
			path = append(path, n)
			if n == "COLLECTION" {
				seen = true
			}
			if cur == nil && n == tag && seen {
				cur, depth = &object{fields: map[string][]string{}}, len(path)
				for _, a := range t.Attr {
					if strings.EqualFold(a.Name.Local, "NAME") {
						cur.name = a.Value
					}
				}
			}
		case xml.CharData:
			if len(path) == 0 {
				continue
			}
			s, n := strings.TrimSpace(string(t)), path[len(path)-1]
			if n == "LINEERROR" && s != "" {
				lineErr = s
			}
			if cur != nil && s != "" && len(path) > depth {
				cur.fields[n] = append(cur.fields[n], s)
			}
		case xml.EndElement:
			if cur != nil && len(path) == depth {
				out = append(out, *cur)
				cur = nil
			}
			if len(path) > 0 {
				path = path[:len(path)-1]
			}
		}
	}
	if lineErr != "" {
		return nil, errors.New("Tally: " + lineErr)
	}
	if !seen {
		return nil, fmt.Errorf("unexpected answer from Tally: %.200s", b)
	}
	return out, nil
}

// Companies lists the companies open in Tally.
func (c *Client) Companies(ctx context.Context) ([]string, error) {
	any := *c
	any.Company = ""
	objs, err := any.collection(ctx, "Company", "NAME", "", "")
	names := []string{}
	for _, o := range objs {
		if n := or(o.name, o.first("NAME")); n != "" {
			names = append(names, n)
		}
	}
	return names, err
}

func (c *Client) Ledgers(ctx context.Context) ([]Ledger, error) {
	// PARTYGSTIN is where older releases keep it; since TallyPrime 3 it is in LEDGSTREGDETAILS.
	objs, err := c.collection(ctx, "Ledger", "NAME, PARENT, PARTYGSTIN, LEDGSTREGDETAILS.*", "", "")
	out := make([]Ledger, 0, len(objs))
	for _, o := range objs {
		g := o.first("PARTYGSTIN")
		if v := o.fields["GSTIN"]; len(v) > 0 {
			g = v[len(v)-1] // the latest registration
		}
		out = append(out, Ledger{Name: or(o.name, o.first("NAME")), Parent: o.first("PARENT"), GSTIN: strings.ToUpper(g)})
	}
	return out, err
}

// FindInvoices returns which of these invoice numbers (upper case) Tally already
// has, as a voucher number or as a reference, in the financial year of date.
func (c *Client) FindInvoices(ctx context.Context, nos []string, date time.Time) (map[string]bool, error) {
	found := map[string]bool{}
	// The whole year, so a voucher whose date was edited is still found.
	y := fyStart(date)
	vars := fmt.Sprintf(`<SVFROMDATE TYPE="Date">%d0401</SVFROMDATE><SVTODATE TYPE="Date">%d0331</SVTODATE>`, y, y+1)
	for len(nos) > 0 {
		n := min(len(nos), 25)
		var conds []string
		want := map[string]bool{}
		for _, no := range nos[:n] {
			if strings.ContainsAny(no, "\"\n") {
				return nil, errors.New("invalid invoice number")
			}
			want[strings.ToUpper(no)] = true
			conds = append(conds, `$VoucherNumber = "`+no+`" OR $Reference = "`+no+`"`)
		}
		nos = nos[n:]
		objs, err := c.collection(ctx, "Voucher", "VOUCHERNUMBER, REFERENCE", strings.Join(conds, " OR "), vars)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			for _, v := range []string{o.first("VOUCHERNUMBER"), o.first("REFERENCE")} {
				if v = strings.ToUpper(v); want[v] {
					found[v] = true
				}
			}
		}
	}
	return found, nil
}

func (c *Client) HasInvoice(ctx context.Context, no string, date time.Time) (bool, error) {
	found, err := c.FindInvoices(ctx, []string{no}, date)
	return found[strings.ToUpper(no)], err
}

// ErrUnknown means the entry was sent but Tally's answer was lost, so it may exist.
var ErrUnknown = errors.New("no clear answer from Tally")

func (c *Client) importXML(ctx context.Context, report, message string) error {
	b, err := c.post(ctx, `<ENVELOPE><HEADER><TALLYREQUEST>Import Data</TALLYREQUEST></HEADER><BODY><IMPORTDATA><REQUESTDESC><REPORTNAME>`+report+
		`</REPORTNAME><STATICVARIABLES><SVCURRENTCOMPANY>`+Esc(c.Company)+`</SVCURRENTCOMPANY></STATICVARIABLES></REQUESTDESC>`+
		`<REQUESTDATA><TALLYMESSAGE xmlns:UDF="TallyUDF">`+message+`</TALLYMESSAGE></REQUESTDATA></IMPORTDATA></BODY></ENVELOPE>`)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnknown, err)
	}
	d := decoder(b)
	counts, lineErrs, tag := map[string]int{}, []string{}, ""
	for {
		t, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnknown, err)
		}
		switch t := t.(type) {
		case xml.StartElement:
			tag = strings.ToUpper(t.Name.Local)
		case xml.EndElement:
			tag = ""
		case xml.CharData:
			s := strings.TrimSpace(string(t))
			if tag == "LINEERROR" && s != "" {
				lineErrs = append(lineErrs, s)
			} else if n, err := strconv.Atoi(s); err == nil {
				counts[tag] = n
			}
		}
	}
	if len(lineErrs) > 0 {
		return errors.New("Tally: " + strings.Join(lineErrs, "; "))
	}
	if counts["EXCEPTIONS"] == 0 && counts["ERRORS"] > 0 {
		return fmt.Errorf("Tally did not create the entry: %.300s", b)
	}
	if counts["EXCEPTIONS"] > 0 || counts["CREATED"]+counts["ALTERED"] != 1 {
		return fmt.Errorf("%w: %.300s", ErrUnknown, b)
	}
	return nil
}

// Entry is one ledger line. Positive amounts are credits, as Tally stores them.
type Entry struct {
	Ledger string
	Amount einvoice.Paise
}

func (c *Client) CreateSales(ctx context.Context, voucherType, party string, inv einvoice.Invoice, credits []Entry) error {
	x, err := SalesXML(voucherType, party, inv, credits)
	if err != nil {
		return err
	}
	return c.importXML(ctx, "Vouchers", x)
}

// SalesXML builds an "Accounting Invoice" sales voucher.
func SalesXML(voucherType, party string, inv einvoice.Invoice, credits []Entry) (string, error) {
	var sum einvoice.Paise
	for _, e := range credits {
		sum += e.Amount
	}
	if sum != inv.Total {
		return "", fmt.Errorf("voucher does not balance: debit %s, credit %s", inv.Total, sum)
	}
	var b strings.Builder
	el := func(tag, v string) {
		if v != "" {
			b.WriteString("<" + tag + ">" + Esc(v) + "</" + tag + ">")
		}
	}
	list := func(tag, item string, vals []string) {
		if len(vals) > 0 {
			b.WriteString("<" + tag + `.LIST TYPE="String">`)
			for _, v := range vals {
				el(item, v)
			}
			b.WriteString("</" + tag + ".LIST>")
		}
	}
	date, state := inv.Date.Format("20060102"), einvoice.StateName(inv.Buyer.StateCode)
	addr := append([]string{}, inv.Buyer.Address...)
	if inv.Buyer.City != "" {
		addr = append(addr, inv.Buyer.City)
	}

	// The same invoice always gets the same REMOTEID, so if it is ever sent twice
	// Tally should update the one voucher instead of adding a second.
	id := Esc(strings.ToUpper("GOL-" + inv.SellerGSTIN + "-" + inv.No))
	b.WriteString(`<VOUCHER REMOTEID="` + id + `" VCHTYPE="` + Esc(voucherType) + `" ACTION="Create" OBJVIEW="Invoice Voucher View">`)
	list("ADDRESS", "ADDRESS", addr)
	list("BASICBUYERADDRESS", "BASICBUYERADDRESS", addr)
	el("DATE", date)
	el("EFFECTIVEDATE", date)
	el("REFERENCEDATE", date)
	el("VOUCHERTYPENAME", voucherType)
	el("VOUCHERNUMBER", inv.No)
	el("REFERENCE", inv.No)
	el("PARTYLEDGERNAME", party)
	el("PARTYNAME", party)
	el("PARTYMAILINGNAME", inv.Buyer.Name)
	el("BASICBUYERNAME", inv.Buyer.Name)
	el("CONSIGNEEMAILINGNAME", inv.Buyer.Name)
	el("GSTREGISTRATIONTYPE", "Regular")
	el("PARTYGSTIN", inv.Buyer.GSTIN)
	el("CONSIGNEEGSTIN", inv.Buyer.GSTIN)
	el("STATENAME", state)
	el("CONSIGNEESTATENAME", state)
	el("COUNTRYOFRESIDENCE", "India")
	el("CONSIGNEECOUNTRYNAME", "India")
	el("PARTYPINCODE", inv.Buyer.Pin)
	el("CONSIGNEEPINCODE", inv.Buyer.Pin)
	el("PLACEOFSUPPLY", einvoice.StateName(inv.POS))
	el("CMPGSTIN", inv.SellerGSTIN)
	el("IRN", inv.IRN)
	el("IRNACKNO", inv.AckNo)
	if t, err := time.Parse("02/01/2006", inv.AckDate); err == nil {
		el("IRNACKDATE", t.Format("20060102"))
	}
	el("NARRATION", narration(inv))
	el("PERSISTEDVIEW", "Invoice Voucher View")
	el("VCHENTRYMODE", "Accounting Invoice")
	el("ISINVOICE", "Yes")

	// A debit is negative with ISDEEMEDPOSITIVE=Yes.
	line := func(ledger string, amount einvoice.Paise, isParty bool, extra string) {
		dr, p := "No", "No"
		if amount < 0 {
			dr = "Yes"
		}
		if isParty {
			p = "Yes"
		}
		b.WriteString("<LEDGERENTRIES.LIST>")
		el("LEDGERNAME", ledger)
		el("ISDEEMEDPOSITIVE", dr)
		el("ISPARTYLEDGER", p)
		el("ISLASTDEEMEDPOSITIVE", dr)
		el("AMOUNT", amount.String())
		b.WriteString(extra + "</LEDGERENTRIES.LIST>")
	}
	line(party, -inv.Total, true, "<BILLALLOCATIONS.LIST><NAME>"+Esc(inv.No)+"</NAME><BILLTYPE>New Ref</BILLTYPE><AMOUNT>"+
		(-inv.Total).String()+"</AMOUNT></BILLALLOCATIONS.LIST>")
	for _, e := range credits {
		if e.Amount != 0 {
			line(e.Ledger, e.Amount, false, "")
		}
	}
	b.WriteString("</VOUCHER>")
	return b.String(), nil
}

func narration(inv einvoice.Invoice) string {
	parts := []string{"Invoice " + inv.No + " dated " + inv.Date.Format("02-01-2006")}
	if inv.JobNo != "" {
		parts = append(parts, "Job: "+inv.JobNo)
	}
	if inv.HBLNo != "" {
		parts = append(parts, "HBL: "+inv.HBLNo)
	}
	for _, it := range inv.Items {
		parts = append(parts, fmt.Sprintf("%s (SAC %s, GST %s%%) %s", it.Description, it.HSN, it.Rate, it.Amount))
	}
	return strings.Join(parts, " | ")
}

// CreateParty creates a customer ledger with its GST registration.
func (c *Client) CreateParty(ctx context.Context, name, group string, inv einvoice.Invoice) error {
	p, from := inv.Buyer, fmt.Sprintf("%d0401", fyStart(inv.Date))
	var addr strings.Builder
	for _, a := range append(append([]string{}, p.Address...), p.City) {
		if a != "" {
			addr.WriteString("<ADDRESS>" + Esc(a) + "</ADDRESS>")
		}
	}
	state := Esc(einvoice.StateName(p.StateCode))
	return c.importXML(ctx, "All Masters", `<LEDGER NAME="`+Esc(name)+`" ACTION="Create"><NAME.LIST><NAME>`+Esc(name)+`</NAME></NAME.LIST>`+
		`<PARENT>`+Esc(group)+`</PARENT><ISBILLWISEON>Yes</ISBILLWISEON><COUNTRYOFRESIDENCE>India</COUNTRYOFRESIDENCE>`+
		`<LEDMAILINGDETAILS.LIST><APPLICABLEFROM>`+from+`</APPLICABLEFROM><ADDRESS.LIST TYPE="String">`+addr.String()+`</ADDRESS.LIST>`+
		`<PINCODE>`+Esc(p.Pin)+`</PINCODE><MAILINGNAME>`+Esc(p.Name)+`</MAILINGNAME><STATE>`+state+`</STATE><COUNTRY>India</COUNTRY></LEDMAILINGDETAILS.LIST>`+
		`<LEDGSTREGDETAILS.LIST><APPLICABLEFROM>`+from+`</APPLICABLEFROM><GSTREGISTRATIONTYPE>Regular</GSTREGISTRATIONTYPE><PLACEOFSUPPLY>`+state+
		`</PLACEOFSUPPLY><GSTIN>`+Esc(p.GSTIN)+`</GSTIN></LEDGSTREGDETAILS.LIST></LEDGER>`)
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// fyStart is the year in which the date's financial year (April-March) began.
func fyStart(d time.Time) int {
	if d.Month() < time.April {
		return d.Year() - 1
	}
	return d.Year()
}
