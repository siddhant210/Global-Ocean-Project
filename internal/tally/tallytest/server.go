// Package tallytest imitates the parts of Tally's XML server the connector
// uses. It is a stand-in for tests and demos, not proof that Tally agrees.
package tallytest

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
)

type Ledger struct{ Name, Parent, GSTIN string }

type Entry struct {
	Name   string `xml:"LEDGERNAME"`
	Debit  string `xml:"ISDEEMEDPOSITIVE"`
	Amount string `xml:"AMOUNT"`
}

type Voucher struct {
	RemoteID  string  `xml:"REMOTEID,attr"`
	Number    string  `xml:"VOUCHERNUMBER"`
	Reference string  `xml:"REFERENCE"`
	Type      string  `xml:"VOUCHERTYPENAME"`
	Date      string  `xml:"DATE"`
	POS       string  `xml:"PLACEOFSUPPLY"`
	Entries   []Entry `xml:"LEDGERENTRIES.LIST"`
}

type Server struct {
	mu       sync.Mutex
	Company  string
	Ledgers  []Ledger
	Vouchers []Voucher
	Forget   bool // accept vouchers but never list them
	Drop     bool // accept a voucher, then lose the connection before answering
}

var wanted = regexp.MustCompile(`VoucherNumber = &#34;([^&]*)&#34;`)

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := io.ReadAll(r.Body)
	q := string(b)
	esc := func(v string) string {
		var sb strings.Builder
		xml.EscapeText(&sb, []byte(v))
		return sb.String()
	}
	list := func(body string) {
		fmt.Fprintf(w, "<ENVELOPE><HEADER><STATUS>1</STATUS></HEADER><BODY><DATA><COLLECTION>%s</COLLECTION></DATA></BODY></ENVELOPE>", body)
	}
	if !strings.Contains(q, "<TYPE>Company</TYPE>") && !strings.Contains(q, "<SVCURRENTCOMPANY>"+esc(s.Company)+"<") {
		fmt.Fprint(w, "<RESPONSE><LINEERROR>Could not set 'SVCurrentCompany'</LINEERROR></RESPONSE>")
		return
	}
	var out strings.Builder
	switch {
	case strings.Contains(q, "<TYPE>Company</TYPE>"):
		list(`<COMPANY NAME="` + esc(s.Company) + `"><NAME>` + esc(s.Company) + `</NAME></COMPANY>`)
	case strings.Contains(q, "<TYPE>Ledger</TYPE>"):
		for _, l := range s.Ledgers {
			// &#4; is what real Tally emits before reserved names
			fmt.Fprintf(&out, `<LEDGER NAME="%s"><PARENT>&#4; %s</PARENT><LEDGSTREGDETAILS.LIST><GSTIN>%s</GSTIN></LEDGSTREGDETAILS.LIST></LEDGER>`, esc(l.Name), esc(l.Parent), l.GSTIN)
		}
		list(out.String())
	case strings.Contains(q, "<TYPE>Voucher</TYPE>"):
		nos := map[string]bool{}
		for _, m := range wanted.FindAllStringSubmatch(q, -1) {
			nos[m[1]] = true
		}
		for _, v := range s.Vouchers {
			if nos[v.Number] && !s.Forget {
				fmt.Fprintf(&out, "<VOUCHER><VOUCHERNUMBER>%s</VOUCHERNUMBER></VOUCHER>", v.Number)
			}
		}
		list(out.String())
	case strings.Contains(q, "Import Data"):
		var in struct {
			V *Voucher `xml:"BODY>IMPORTDATA>REQUESTDATA>TALLYMESSAGE>VOUCHER"`
			L *struct {
				Name   string `xml:"NAME,attr"`
				Parent string `xml:"PARENT"`
				GSTIN  string `xml:"LEDGSTREGDETAILS.LIST>GSTIN"`
			} `xml:"BODY>IMPORTDATA>REQUESTDATA>TALLYMESSAGE>LEDGER"`
		}
		fail := ""
		if err := xml.Unmarshal(b, &in); err != nil {
			fail = err.Error()
		}
		if in.L != nil {
			s.Ledgers = append(s.Ledgers, Ledger{in.L.Name, in.L.Parent, in.L.GSTIN})
		}
		if in.V != nil {
			for _, e := range in.V.Entries {
				ok := false
				for _, l := range s.Ledgers {
					ok = ok || l.Name == e.Name
				}
				if !ok {
					fail = "Ledger '" + e.Name + "' does not exist!"
				}
			}
			if fail == "" {
				s.Vouchers = append(s.Vouchers, *in.V)
			}
		}
		if s.Drop {
			panic(http.ErrAbortHandler)
		}
		if fail != "" {
			fmt.Fprintf(w, "<RESPONSE><LINEERROR>%s</LINEERROR><CREATED>0</CREATED><ERRORS>1</ERRORS></RESPONSE>", esc(fail))
			return
		}
		fmt.Fprint(w, "<RESPONSE><CREATED>1</CREATED><ALTERED>0</ALTERED><ERRORS>0</ERRORS><EXCEPTIONS>0</EXCEPTIONS></RESPONSE>")
	}
}

// Demo is a company with the ledgers the default mapping needs.
func Demo() *Server {
	s := &Server{Company: "Demo Logistics & Co 26-27"}
	for _, n := range []string{"OCEAN FREIGHT SALES TAXABLE 996521", "AGENCY SALES - TAXABLE", "TRANSPORTATION CHARGES @ 18 %(996511)",
		"CFS TAXABLE SALES ( 996711 )", "INSURANCE CHARGES SALES TAXABLE(996759)", "LOCAL TAXABLE SALES (996759)",
		"DETENTION TAXABLE SALES(996759)", "ENDORSEMENT CHARGES"} {
		s.Ledgers = append(s.Ledgers, Ledger{Name: n, Parent: "Sales Accounts"})
	}
	for _, n := range []string{"OUTPUT CGST", "OUTPUT SGST", "OUTPUT IGST"} {
		s.Ledgers = append(s.Ledgers, Ledger{Name: n, Parent: "Duties & Taxes"})
	}
	s.Ledgers = append(s.Ledgers, Ledger{Name: "Rounding Off", Parent: "Indirect Incomes"})
	return s
}
