// connector is the program installed on the client's PC next to Tally.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"gol-tally-connector/internal/app"
	"gol-tally-connector/internal/license"
)

func main() {
	port := flag.Int("port", 8765, "port for this program's own screen (not Tally's port)")
	dir := flag.String("data", "", "folder for settings, licence and history")
	noBrowser := flag.Bool("no-browser", false, "do not open the browser")
	flag.Parse()
	if err := run(*port, *dir, !*noBrowser); err != nil {
		fmt.Println("ERROR:", err)
		fmt.Println("Press Enter to close.")
		fmt.Scanln()
		os.Exit(1)
	}
}

func run(port int, dir string, browser bool) error {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		dir = filepath.Join(base, "GOLTallyConnector")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("port %d is busy. If the connector is already running, open http://%s - otherwise start it with -port 8766 (%w)", port, addr, err)
	}
	a, err := app.New(dir, license.Check)
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	srv := &http.Server{Handler: a.Handler(addr, stop), ReadHeaderTimeout: 10 * time.Second}
	go a.AutoSync(ctx)
	go func() {
		<-ctx.Done()
		srv.Shutdown(context.Background())
	}()

	fmt.Println("GOL Tally Connector is running at http://" + addr)
	fmt.Println("Keep this window open. Closing it stops the connector.")
	if browser {
		open("http://" + addr)
	}
	if err := srv.Serve(ln); err != http.ErrServerClosed {
		return err
	}
	return nil
}

func open(url string) {
	if runtime.GOOS == "windows" {
		exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	}
}
