# GOL Tally Connector

A Windows program that reads sales invoices made in ENVOSYS and posts them to TallyPrime as sales vouchers.

    ENVOSYS (website) --> JSON folder, JSON file or web API --> GOLTallyConnector.exe --> Tally port (9000)

## Install at the client

1. In TallyPrime press F1 > Settings > Connectivity. Set *TallyPrime acts as* to **Both** and *Port* to **9000**. Restart Tally and open the company.
2. Run `GOLTallyConnector.exe` on the same PC. It opens its screen in the browser. Keep its black window open.
3. **Licence** tab: send the machine ID to the licence issuer, paste the key that comes back, press Activate.
4. **Settings** tab: check the port, press Connect, choose the company, set the JSON folder, press Save.
5. **Invoices** tab: Fetch invoices, check the ledgers, tick, Post to Tally.

Settings, licence and history are in `%AppData%\GOLTallyConnector`.

## First test: use a backup copy of the company

Post one invoice, then check in Tally:

- The voucher number is the ENVOSYS number. The Sales voucher type must use **Manual** numbering (or Automatic with manual override).
- Party, sales ledgers, IGST or CGST/SGST and total are right.
- The voucher is not under *Uncertain Transactions* in GSTR-1. The connector sends no GST rate; Tally takes it from the sales ledger.
- Posting the same invoice again says "Already in Tally".

Tally in Educational mode accepts only some dates (1, 2 and 31), so use a licensed Tally.

## Issue a licence

Keep `keygen.exe` and `private.key` together in one folder, on your own PC only. Run `keygen.exe` and answer the questions. A licence is tied to one PC, one PAN (all its GSTINs) and an expiry date.
Losing `private.key` means building a new connector with a new key pair. Never commit it.

## How invoices become vouchers

| JSON | Tally |
|---|---|
| `DocDtls.No`, `Dt` | Voucher number, reference, bill reference, date |
| `BuyerDtls.Gstin` | Customer ledger with the same GSTIN. Several: you choose. None: choose or create |
| `ItemList[].AssAmt` | Sales ledger chosen by SAC or description on the Ledger mapping tab |
| `ValDtls` GST | OUTPUT CGST / SGST / IGST |
| Difference up to Rs 2 | Rounding Off |

An invoice is held back, with the reason shown, if amounts do not add up, a ledger is missing, or it is something not built yet: credit/debit notes, SEZ/export, reverse charge, cess, invoice-level discount or other charges.

### No duplicate entries

1. Fetch and Refresh look every invoice number up in Tally, so ones already there (also typed by hand) show "Already in Tally" and cannot be ticked.
2. The number is looked up again just before posting. If the lookup fails, nothing is posted.
3. Each send is written to the local history first. If the answer is lost, or the voucher is no longer found, the invoice is held until someone presses **Post again**.
4. Every invoice carries a fixed ID (`REMOTEID`), meant to make Tally update the same voucher if it ever arrives twice.

The lookup matches the voucher number or the reference. A voucher typed in Tally under some other number is not recognised.

## What to ask Dyne for (web API)

A GET address that takes a from and to date and returns final invoices only, not proformas:

    GET https://<server>/api/invoices?from={from}&to={to}     dates are yyyy-mm-dd
    Header: <name>: <key>

It must return an array of the same JSON as today's e-invoice file, or `{"data":[...]}`, **without** `CDKey`, `EInvUserName`, `EInvPassword`, `EFUserName` and `EFPassword`. It should use HTTPS.
Optional extra block per invoice: `"TallyDtls":{"JobNo":"","HblNo":"","Irn":"","AckNo":"","AckDt":"dd/mm/yyyy"}`.

## Develop

`./build.sh` runs the checks and tests and builds `dist/`. `mocktally` imitates Tally for trying the screens; it does not prove real Tally accepts a voucher.
