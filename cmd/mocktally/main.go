// mocktally pretends to be Tally on port 9000, for trying the connector without it.
package main

import (
	"fmt"
	"net/http"

	"gol-tally-connector/internal/tally/tallytest"
)

func main() {
	fmt.Println("Pretend Tally on http://127.0.0.1:9000")
	fmt.Println(http.ListenAndServe("127.0.0.1:9000", tallytest.Demo()))
}
