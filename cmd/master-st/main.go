// Master ST: DVB / IPTV streaming panel with an Astra compatible config and API.
package main

import (
	"bufio"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"masterst/internal/api"
	"masterst/internal/config"
	"masterst/internal/engine"
	"masterst/internal/version"
)

//go:embed web
var webFS embed.FS

const unit = `[Unit]
Description=Master ST streaming panel (%%N)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
LimitNOFILE=1048576
ExecStart=%s -c /etc/master-st/%%p.conf -p %d --log /var/log/%%p.log --no-stdout%s
ExecReload=/bin/kill -s HUP $MAINPID
KillMode=process
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
`

func main() {
	if len(os.Args) > 1 && os.Args[1] == "init" {
		initService(os.Args[2:])
		return
	}
	cfgPath := flag.String("c", "/etc/master-st/master-st.conf", "configuration file")
	port := flag.Int("p", 8000, "http port")
	logPath := flag.String("log", "", "log file")
	noStdout := flag.Bool("no-stdout", false, "do not log to stdout")
	passive := flag.Bool("passive", false, "never tune adapters; only read adapters used by another program")
	showVer := flag.Bool("version", false, "print version")
	reset := flag.Bool("reset-password", false, "set a user password: -reset-password <login> <password>")
	rollback := flag.Bool("rollback", false, "restore the previous binary")
	flag.Parse()

	if *showVer {
		fmt.Printf("%s %s (%s)\n", version.Name, version.Version, version.Build)
		return
	}
	bin, _ := os.Executable()
	bin, _ = filepath.EvalSymlinks(bin)
	if *rollback {
		if err := os.Rename(bin+".prev", bin); err != nil {
			fmt.Println("rollback:", err)
			os.Exit(1)
		}
		fmt.Println("restored previous version")
		return
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *reset {
		login, pass := flag.Arg(0), flag.Arg(1)
		if login == "" || pass == "" {
			in := bufio.NewReader(os.Stdin)
			fmt.Print("Login: ")
			login, _ = in.ReadString('\n')
			fmt.Print("Password: ")
			pass, _ = in.ReadString('\n')
		}
		login, pass = strings.TrimSpace(login), strings.TrimSpace(pass)
		u := cfg.Users()[login]
		if u == nil {
			u = config.M{"type": float64(1), "created": float64(time.Now().Unix())}
		}
		u["enable"] = true
		u["cipher"] = api.Cipher(login, pass)
		delete(u, "password")
		if err := cfg.SetUser(login, u); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		fmt.Println("password updated for", login, "(restart the service to apply)")
		return
	}
	if len(cfg.Users()) == 0 {
		cfg.SetUser("admin", config.M{"enable": true, "type": float64(1), "cipher": api.Cipher("admin", "admin"), "created": float64(time.Now().Unix())})
	}

	log := engine.NewLog(*logPath, !*noStdout)
	m := engine.New(cfg, log)
	m.Passive = *passive
	web, _ := fs.Sub(webFS, "web")
	srv := &api.Server{Cfg: cfg, M: m, Log: log, Web: web, Started: time.Now(),
		Updater: &api.Updater{Bin: bin, Before: func() { stopWithin(m, 3*time.Second) }}}
	m.OnEvent = func(_ string, d map[string]any) { srv.Broadcast(d) }
	log.OnEntry = func(e engine.LogEntry) {
		srv.Broadcast(map[string]any{"scope": "log_event", "log": []engine.LogEntry{e}})
	}
	h := srv.Handler()
	log.Info("%s %s (%s) started on port %d%s", version.Name, version.Version, version.Build, *port, map[bool]string{true: " [passive]"}[*passive])
	m.Apply()

	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGHUP)
		for range sig {
			if c, err := config.Load(*cfgPath); err == nil {
				cfg.Replace(c.Snapshot())
				m.Apply()
				log.Info("configuration reloaded")
			}
		}
	}()
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
		<-sig
		stopWithin(m, 3*time.Second)
		os.Exit(0)
	}()
	if err := http.ListenAndServe(fmt.Sprintf(":%d", *port), h); err != nil {
		log.Error("http: %v", err)
		os.Exit(1)
	}
}

// initService installs the systemd unit: master-st init [port] [name] [--passive]
func initService(args []string) {
	port, name, extra := 8000, "master-st", ""
	for _, a := range args {
		if a == "--passive" || a == "-passive" {
			extra = " -passive"
		} else if n := atoi(a); n > 0 {
			port = n
		} else if a != "" {
			name = a
		}
	}
	bin, _ := os.Executable()
	bin, _ = filepath.EvalSymlinks(bin)
	os.MkdirAll("/etc/master-st", 0o755)
	path := "/etc/systemd/system/" + name + ".service"
	if err := os.WriteFile(path, []byte(fmt.Sprintf(unit, bin, port, extra)), 0o644); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	fmt.Printf("installed %s (port %d). run: systemctl daemon-reload && systemctl enable --now %s\n", path, port, name)
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func stopWithin(m *engine.Manager, d time.Duration) {
	done := make(chan struct{})
	go func() { m.StopAll(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
	}
}
