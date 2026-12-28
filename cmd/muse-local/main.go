package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"muse-local/internal/account"
	"muse-local/internal/localserver"
	"muse-local/internal/openai"
	"muse-local/internal/secrets"
	"muse-local/internal/webui"
)

const version = "0.1.0"

func main() {
	if err := run(); err != nil {
		log.SetFlags(0)
		log.Fatal(err)
	}
}

func run() error {
	listen := flag.String("listen", envOr("MUSE_LISTEN", "127.0.0.1:8317"), "Local listening address")
	dataDir := flag.String("data-dir", envOr("MUSE_DATA_DIR", "data"), "Directory for protected credentials and generated files")
	proxy := flag.String("proxy", os.Getenv("MUSE_PROXY"), "Upstream HTTP(S)/SOCKS5 proxy, direct, or empty to inherit environment")
	open := flag.Bool("open", false, "Open the local control panel in your default browser")
	printURL := flag.Bool("print-url", false, "Print the local control panel URL and exit")
	showVersion := flag.Bool("version", false, "Print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("muse-local " + version)
		return nil
	}
	host, port, err := validateListen(*listen)
	if err != nil {
		return err
	}
	absData, err := filepath.Abs(*dataDir)
	if err != nil {
		return errors.New("could not resolve data directory")
	}
	baseURL := "http://" + net.JoinHostPort(host, port)
	var listener net.Listener
	if !*printURL {
		listener, err = net.Listen("tcp", *listen)
		if err != nil {
			return fmt.Errorf("could not listen on %s, check whether Muse Local is already running", *listen)
		}
		defer listener.Close()
		if port == "0" {
			_, actualPort, _ := net.SplitHostPort(listener.Addr().String())
			baseURL = "http://" + net.JoinHostPort(host, actualPort)
		}
	}
	key, err := loadAPIKey(filepath.Join(absData, "api-key.dat"))
	if err != nil {
		return err
	}
	panelURL := baseURL + "/#key=" + url.QueryEscape(key)
	if *printURL {
		fmt.Println(panelURL)
		return nil
	}
	manager, err := account.New(account.Options{DataDir: absData, Proxy: *proxy, Timezone: "Asia/Shanghai", ChatTimeout: 3 * time.Minute, GenerateTimeout: 10 * time.Minute})
	if err != nil {
		return fmt.Errorf("could not open account pool, check local data access and Windows user profile: %w", err)
	}
	defer manager.Close()
	manager.StartUsageRefresh()
	proxyLabel := *proxy
	if proxyLabel == "" {
		proxyLabel = "inherit environment"
	} else if u, e := url.Parse(proxyLabel); e == nil && u.Host != "" {
		u.User = nil
		proxyLabel = u.String()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	handler := localserver.New(localserver.Options{
		APIKey: key, BaseURL: baseURL, Proxy: proxyLabel, DataDir: absData, Version: version,
		Accounts: manager.Handler(), API: openai.New(manager, filepath.Join(absData, "media")), UI: webui.Handler(),
		Shutdown: stop,
	})
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	fmt.Printf("Muse Local %s\nOpenAI Base URL  %s/v1\nControl panel    %s\n\nKeep the control panel link private. Press Ctrl+C to stop.\n", version, baseURL, panelURL)
	if *open {
		if err := openBrowser(panelURL); err != nil {
			fmt.Println("Could not open browser automatically. Open the control panel link above.")
		}
	}
	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
		}
		return nil
	}
}

func loadAPIKey(path string) (string, error) {
	if supplied := os.Getenv("MUSE_API_KEY"); supplied != "" {
		if !validAPIKey(supplied) {
			return "", errors.New("MUSE_API_KEY must contain at least 32 printable ASCII characters without whitespace")
		}
		return supplied, nil
	}
	b, err := secrets.ReadFile(path)
	if err == nil {
		key := string(b)
		if !validAPIKey(key) {
			return "", errors.New("stored local API key is invalid")
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("could not unlock the local API key with this Windows user")
	}
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", errors.New("could not generate a local API key")
	}
	key := "sk-muse-" + hex.EncodeToString(random)
	if err := secrets.WriteFile(path, []byte(key)); err != nil {
		return "", errors.New("could not save the local API key")
	}
	return key, nil
}

func validAPIKey(key string) bool {
	if len(key) < 32 {
		return false
	}
	for _, c := range key {
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}

func validateListen(listen string) (string, string, error) {
	host, port, err := net.SplitHostPort(listen)
	n, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || n < 0 || n > 65535 || !(strings.EqualFold(host, "localhost") || net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback()) {
		return "", "", errors.New("--listen must specify a localhost address and numeric port, such as 127.0.0.1:8317")
	}
	return host, strconv.Itoa(n), nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func openBrowser(target string) error {
	var command *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		command = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", target)
	case "darwin":
		command = exec.Command("open", target)
	default:
		command = exec.Command("xdg-open", target)
	}
	return command.Run()
}
