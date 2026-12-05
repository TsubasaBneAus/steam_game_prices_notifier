package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	runDirPrefix      = "/tmp/sgpn-verify-"
	evidenceBaseDir   = "/tmp/sgpn-verify-evidence"
	notionAPIVersion  = "2022-06-28"
	defaultPageSize   = 100
	defaultLambdaARN  = "arn:aws:lambda:ap-northeast-1:000000000000:function:steam-game-prices-notifier-lambda"
	defaultEventJSON  = `{"version":"0","id":"verify-event-001","detail-type":"Scheduled Event","source":"aws.events","account":"000000000000","time":"2026-01-01T09:00:00Z","region":"ap-northeast-1","resources":["arn:aws:events:ap-northeast-1:000000000000:rule/steam-game-prices-notifier-rule"],"detail":{}}`
	defaultSteamUID   = "dummy_steam_user_id"
	defaultNotionKey  = "dummy_notion_api_key"
	defaultNotionDBID = "dummy_notion_database_id"
	defaultWebhookID  = "dummy_discord_webhook_id"
	defaultWebhookTok = "dummy_discord_webhook_token"
)

var allowedProxyHosts = map[string]bool{
	"api.steampowered.com:443":   true,
	"store.steampowered.com:443": true,
	"api.notion.com:443":         true,
	"discord.com:443":            true,
}

type RunState struct {
	RunID        string `json:"run_id"`
	PID          int    `json:"pid"`
	RepoRoot     string `json:"repo_root"`
	GitRev       string `json:"git_rev"`
	BinaryPath   string `json:"binary_path"`
	BinarySHA256 string `json:"binary_sha256"`
	CAPath       string `json:"ca_path"`
	CtrlAddr     string `json:"ctrl_addr"`
	RIEAddr      string `json:"rie_addr"`
	ProxyAddr    string `json:"proxy_addr"`
	StartedAt    string `json:"started_at"`
}

type SeedPayload struct {
	ExpectedEnv     map[string]string               `json:"expected_env"`
	SteamWishlist   []uint64                        `json:"steam_wishlist"`
	SteamAppDetails map[string]SteamAppDetailConfig `json:"steam_appdetails"`
	NotionPages     []NotionPage                    `json:"notion_pages"`
	NotionPageSize  int                             `json:"notion_page_size"`
	Faults          map[string]int                  `json:"faults"`
}

type SteamAppDetailConfig struct {
	Title       string  `json:"title"`
	FinalPrice  *uint64 `json:"final_price"`
	ReleaseDate string  `json:"release_date"`
}

type NotionPage struct {
	ID         string          `json:"id,omitempty"`
	InTrash    bool            `json:"in_trash,omitempty"`
	Parent     *NotionParent   `json:"parent,omitempty"`
	Properties json.RawMessage `json:"properties"`
}

type NotionParent struct {
	Type       string `json:"type,omitempty"`
	DatabaseID string `json:"database_id"`
}

type DiscordMessageRecord struct {
	Index     int    `json:"index"`
	WebhookID string `json:"webhook_id"`
	Content   string `json:"content"`
	RuneCount int    `json:"rune_count"`
}

type RequestRecord struct {
	Index      int    `json:"index"`
	Timestamp  string `json:"timestamp"`
	Host       string `json:"host"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	RawQuery   string `json:"raw_query,omitempty"`
	StatusCode int    `json:"status_code"`
}

type Invocation struct {
	RequestID string
	EventBody string
	Done      chan struct{}
	Status    string
	Body      string
	Error     string
}

type ServerState struct {
	mu                  sync.Mutex
	runState            RunState
	expectedEnv         map[string]string
	steamWishlist       []uint64
	steamAppDetails     map[string]SteamAppDetailConfig
	notionActivePages   map[string]NotionPage
	notionArchivedPages map[string]NotionPage
	notionPageSize      int
	createdCounter      int
	faults              map[string]int
	discordMessages     []DiscordMessageRecord
	requests            []RequestRecord
	blockedHosts        []string
	nextInvocations     chan *Invocation
	invocations         map[string]*Invocation
}

func newServerState(rs RunState) *ServerState {
	return &ServerState{
		runState: rs,
		expectedEnv: map[string]string{
			"STEAM_USER_ID":         defaultSteamUID,
			"NOTION_API_KEY":        defaultNotionKey,
			"NOTION_DATABASE_ID":    defaultNotionDBID,
			"DISCORD_WEBHOOK_ID":    defaultWebhookID,
			"DISCORD_WEBHOOK_TOKEN": defaultWebhookTok,
		},
		steamAppDetails:     make(map[string]SteamAppDetailConfig),
		notionActivePages:   make(map[string]NotionPage),
		notionArchivedPages: make(map[string]NotionPage),
		notionPageSize:      defaultPageSize,
		faults:              make(map[string]int),
		nextInvocations:     make(chan *Invocation, 32),
		invocations:         make(map[string]*Invocation),
	}
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	subcmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch subcmd {
	case "launch":
		err = cmdLaunch(args)
	case "serve":
		err = cmdServe(args)
	case "doctor":
		err = cmdDoctor(args)
	case "seed":
		err = cmdSeed(args)
	case "invoke":
		err = cmdInvoke(args)
	case "state":
		err = cmdControlGet("state", "/state", args)
	case "notion":
		err = cmdControlGet("notion", "/notion", args)
	case "discord":
		err = cmdControlGet("discord", "/discord", args)
	case "requests":
		err = cmdControlGet("requests", "/requests", args)
	case "cleanup":
		err = cmdCleanup(args)
	case "-h", "--help", "help":
		usage()
		return
	default:
		err = fmt.Errorf("unknown subcommand %q", subcmd)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `Usage: verify-notifier <subcommand> [flags]

Subcommands:
  launch    Build real lambda binary, generate ephemeral TLS CA, start harness daemon, and seed baseline
  doctor    Verify daemon health, binary hash, CA cert, and egress blocking (read-only)
  seed      Replace in-memory Steam/Notion/Discord scenario from a JSON file
  invoke    Run one Lambda invocation against the local RIE and proxy, saving evidence artifacts
  state     Print combined Notion, Discord, and request state
  notion    Print active and archived Notion DB pages
  discord   Print captured Discord webhook messages
  requests  Print captured upstream requests and blocked hosts
  cleanup   Stop the harness daemon by recorded PID and remove the scratch run dir (preserves evidence)`)
}

func resolveRunID(flagVal string, generate bool) (string, error) {
	id := strings.TrimSpace(flagVal)
	if id == "" {
		id = strings.TrimSpace(os.Getenv("SGPN_VERIFY_RUN_ID"))
	}
	if id == "" {
		if !generate {
			return "", errors.New("missing --run-id or SGPN_VERIFY_RUN_ID")
		}
		id = fmt.Sprintf("run-%d-%d", time.Now().Unix(), os.Getpid())
	}
	if strings.Contains(id, "/") || strings.Contains(id, "..") {
		return "", fmt.Errorf("invalid run-id %q", id)
	}
	return id, nil
}

func runDirFor(runID string) string {
	return runDirPrefix + runID
}

func evidenceBaseFor(runID string) string {
	return filepath.Join(evidenceBaseDir, runID)
}

func readRunState(runDir string) (RunState, error) {
	var rs RunState
	data, err := os.ReadFile(filepath.Join(runDir, "state.json"))
	if err != nil {
		return rs, err
	}
	if err := json.Unmarshal(data, &rs); err != nil {
		return rs, err
	}
	return rs, nil
}

func writeJSONAtomic(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func cmdLaunch(args []string) error {
	fs := flag.NewFlagSet("launch", flag.ContinueOnError)
	runIDFlag := fs.String("run-id", "", "Unique verification run ID (defaults to SGPN_VERIFY_RUN_ID or generated)")
	repoRootFlag := fs.String("repo-root", ".", "Repository root directory")
	seedFlag := fs.String("seed", "", "Optional path to seed JSON file (defaults to .agents/skills/verify/fixtures/baseline.json if present)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	runID, err := resolveRunID(*runIDFlag, true)
	if err != nil {
		return err
	}
	repoRoot, err := filepath.Abs(*repoRootFlag)
	if err != nil {
		return err
	}
	runDir := runDirFor(runID)

	if pidData, err := os.ReadFile(filepath.Join(runDir, "harness.pid")); err == nil {
		if oldPID, convErr := strconv.Atoi(strings.TrimSpace(string(pidData))); convErr == nil && isPIDAlive(oldPID) {
			return fmt.Errorf("run %q already active with PID %d (run cleanup first or use a distinct --run-id)", runID, oldPID)
		}
	}

	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return err
	}

	binaryPath := filepath.Join(runDir, "bootstrap")
	buildCmd := exec.Command("go", "build", "-tags", "lambda.norpc", "-o", binaryPath, "./cmd")
	buildCmd.Dir = repoRoot
	var buildOut bytes.Buffer
	buildCmd.Stdout = &buildOut
	buildCmd.Stderr = &buildOut
	if err := buildCmd.Run(); err != nil {
		return fmt.Errorf("failed to build ./cmd: %w\n%s", err, buildOut.String())
	}

	binSHA, err := fileSHA256(binaryPath)
	if err != nil {
		return err
	}

	gitRev := "unknown"
	gitCmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	gitCmd.Dir = repoRoot
	if out, err := gitCmd.Output(); err == nil {
		gitRev = strings.TrimSpace(string(out))
	}

	caPath := filepath.Join(runDir, "ca.pem")
	leafCertPath := filepath.Join(runDir, "leaf.pem")
	leafKeyPath := filepath.Join(runDir, "leaf-key.pem")
	if err := generateCertificates(caPath, leafCertPath, leafKeyPath); err != nil {
		return fmt.Errorf("failed to generate ephemeral TLS certificates: %w", err)
	}

	selfExe, err := os.Executable()
	if err != nil {
		return err
	}

	logPath := filepath.Join(runDir, "harness.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()

	serveCmd := exec.Command(
		selfExe,
		"serve",
		"--run-id", runID,
		"--run-dir", runDir,
		"--repo-root", repoRoot,
		"--git-rev", gitRev,
		"--binary-path", binaryPath,
		"--binary-sha256", binSHA,
		"--ca-path", caPath,
		"--leaf-cert", leafCertPath,
		"--leaf-key", leafKeyPath,
	)
	serveCmd.Stdout = logFile
	serveCmd.Stderr = logFile
	serveCmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := serveCmd.Start(); err != nil {
		return fmt.Errorf("failed to start harness daemon: %w", err)
	}

	pid := serveCmd.Process.Pid
	if err := os.WriteFile(filepath.Join(runDir, "harness.pid"), []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		_ = syscall.Kill(pid, syscall.SIGTERM)
		return err
	}
	_ = serveCmd.Process.Release()

	deadline := time.Now().Add(5 * time.Second)
	var rs RunState
	ready := false
	client := &http.Client{Timeout: 500 * time.Millisecond}
	for time.Now().Before(deadline) {
		if !isPIDAlive(pid) {
			logBytes, _ := os.ReadFile(logPath)
			return fmt.Errorf("harness daemon exited prematurely: %s", string(logBytes))
		}
		if loaded, err := readRunState(runDir); err == nil && loaded.CtrlAddr != "" {
			resp, err := client.Get("http://" + loaded.CtrlAddr + "/healthz")
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					rs = loaded
					ready = true
					break
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ready {
		_ = syscall.Kill(pid, syscall.SIGTERM)
		return errors.New("timed out waiting for harness daemon to become ready")
	}

	seedPath := strings.TrimSpace(*seedFlag)
	if seedPath == "" {
		defaultSeed := filepath.Join(repoRoot, ".agents", "skills", "verify", "fixtures", "baseline.json")
		if _, err := os.Stat(defaultSeed); err == nil {
			seedPath = defaultSeed
		}
	}
	if seedPath != "" {
		if err := postSeedFile(rs.CtrlAddr, seedPath); err != nil {
			_ = syscall.Kill(pid, syscall.SIGTERM)
			return fmt.Errorf("failed to load seed %q: %w", seedPath, err)
		}
	}

	return printJSON(map[string]any{
		"run_id":        rs.RunID,
		"run_dir":       runDir,
		"evidence_dir":  evidenceBaseFor(runID),
		"pid":           rs.PID,
		"ctrl_addr":     rs.CtrlAddr,
		"rie_addr":      rs.RIEAddr,
		"proxy_addr":    rs.ProxyAddr,
		"git_rev":       rs.GitRev,
		"binary_sha256": rs.BinarySHA256,
		"seed_file":     seedPath,
	})
}

func generateCertificates(caPath, leafCertPath, leafKeyPath string) error {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	caSerial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return err
	}
	now := time.Now().Add(-5 * time.Minute)
	caTmpl := &x509.Certificate{
		SerialNumber: caSerial,
		Subject: pkix.Name{
			CommonName:   "SGPN Verification Ephemeral CA",
			Organization: []string{"sgpn-verify"},
		},
		NotBefore:             now,
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return err
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		return err
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	leafSerial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return err
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: leafSerial,
		Subject: pkix.Name{
			CommonName:   "sgpn-verify-proxy-leaf",
			Organization: []string{"sgpn-verify"},
		},
		NotBefore: now,
		NotAfter:  now.Add(24 * time.Hour),
		KeyUsage:  x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{
			x509.ExtKeyUsageServerAuth,
		},
		DNSNames: []string{
			"api.steampowered.com",
			"store.steampowered.com",
			"api.notion.com",
			"discord.com",
		},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caTmpl, &leafKey.PublicKey, caKey)
	if err != nil {
		return err
	}
	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	if err := os.WriteFile(leafCertPath, leafPEM, 0o600); err != nil {
		return err
	}
	leafKeyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		return err
	}
	leafKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: leafKeyDER})
	return os.WriteFile(leafKeyPath, leafKeyPEM, 0o600)
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	runID := fs.String("run-id", "", "")
	runDir := fs.String("run-dir", "", "")
	repoRoot := fs.String("repo-root", "", "")
	gitRev := fs.String("git-rev", "", "")
	binaryPath := fs.String("binary-path", "", "")
	binarySHA := fs.String("binary-sha256", "", "")
	caPath := fs.String("ca-path", "", "")
	leafCertPath := fs.String("leaf-cert", "", "")
	leafKeyPath := fs.String("leaf-key", "", "")
	if err := fs.Parse(args); err != nil {
		return err
	}

	leafCert, err := tls.LoadX509KeyPair(*leafCertPath, *leafKeyPath)
	if err != nil {
		return err
	}

	ctrlLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	rieLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}

	rs := RunState{
		RunID:        *runID,
		PID:          os.Getpid(),
		RepoRoot:     *repoRoot,
		GitRev:       *gitRev,
		BinaryPath:   *binaryPath,
		BinarySHA256: *binarySHA,
		CAPath:       *caPath,
		CtrlAddr:     ctrlLn.Addr().String(),
		RIEAddr:      rieLn.Addr().String(),
		ProxyAddr:    proxyLn.Addr().String(),
		StartedAt:    time.Now().UTC().Format(time.RFC3339),
	}

	st := newServerState(rs)

	tlsChLn := newChanListener(proxyLn.Addr())
	tlsConfig := &tls.Config{
		Certificates: []tls.Certificate{leafCert},
		NextProtos:   []string{"http/1.1"},
	}

	shutdownCh := make(chan struct{})
	var shutdownOnce sync.Once
	triggerShutdown := func() {
		shutdownOnce.Do(func() { close(shutdownCh) })
	}

	ctrlSrv := &http.Server{Handler: st.controlMux(triggerShutdown)}
	rieSrv := &http.Server{Handler: st.rieMux()}
	externalSrv := &http.Server{Handler: st.externalAPIMux()}
	proxySrv := &http.Server{Handler: st.proxyHandler(tlsChLn, tlsConfig)}

	if err := writeJSONAtomic(filepath.Join(*runDir, "state.json"), rs); err != nil {
		return err
	}

	errCh := make(chan error, 4)
	go func() { errCh <- ctrlSrv.Serve(ctrlLn) }()
	go func() { errCh <- rieSrv.Serve(rieLn) }()
	go func() { errCh <- externalSrv.Serve(tlsChLn) }()
	go func() { errCh <- proxySrv.Serve(proxyLn) }()

	select {
	case <-shutdownCh:
	case serveErr := <-errCh:
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			return serveErr
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = ctrlSrv.Shutdown(ctx)
	_ = rieSrv.Shutdown(ctx)
	_ = proxySrv.Shutdown(ctx)
	_ = externalSrv.Shutdown(ctx)
	tlsChLn.Close()
	return nil
}

type chanListener struct {
	addr   net.Addr
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newChanListener(addr net.Addr) *chanListener {
	return &chanListener{
		addr:   addr,
		conns:  make(chan net.Conn, 64),
		closed: make(chan struct{}),
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return l.addr }

func (l *chanListener) Enqueue(c net.Conn) bool {
	select {
	case l.conns <- c:
		return true
	case <-l.closed:
		return false
	}
}

type bufferedConn struct {
	net.Conn
	r io.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) {
	return b.r.Read(p)
}

func (st *ServerState) proxyHandler(tlsLn *chanListener, tlsCfg *tls.Config) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
			return
		}
		target := r.Host
		if target == "" {
			target = r.URL.Host
		}
		if !allowedProxyHosts[target] {
			if r.Header.Get("X-Doctor-Probe") != "1" {
				st.mu.Lock()
				st.blockedHosts = append(st.blockedHosts, target)
				st.mu.Unlock()
			}
			http.Error(w, fmt.Sprintf("host %q blocked by verification proxy", target), http.StatusForbidden)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
			return
		}
		rawConn, bufrw, err := hj.Hijack()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if _, err := io.WriteString(rawConn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			_ = rawConn.Close()
			return
		}
		var baseConn net.Conn = rawConn
		if bufrw != nil && bufrw.Reader.Buffered() > 0 {
			baseConn = &bufferedConn{
				Conn: rawConn,
				r:    io.MultiReader(bufrw.Reader, rawConn),
			}
		}
		tlsConn := tls.Server(baseConn, tlsCfg)
		if !tlsLn.Enqueue(tlsConn) {
			_ = tlsConn.Close()
		}
	})
}

func (st *ServerState) controlMux(triggerShutdown func()) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		rs := st.runState
		st.mu.Unlock()
		writeJSONResponse(w, http.StatusOK, map[string]any{
			"status":        "ok",
			"run_id":        rs.RunID,
			"pid":           rs.PID,
			"git_rev":       rs.GitRev,
			"binary_path":   rs.BinaryPath,
			"binary_sha256": rs.BinarySHA256,
			"ca_path":       rs.CAPath,
			"ctrl_addr":     rs.CtrlAddr,
			"rie_addr":      rs.RIEAddr,
			"proxy_addr":    rs.ProxyAddr,
			"started_at":    rs.StartedAt,
		})
	})

	mux.HandleFunc("POST /seed", func(w http.ResponseWriter, r *http.Request) {
		var payload SeedPayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		st.applySeed(payload)
		writeJSONResponse(w, http.StatusOK, map[string]any{
			"status":         "seeded",
			"wishlist_count": len(payload.SteamWishlist),
			"notion_pages":   len(payload.NotionPages),
		})
	})

	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(w, http.StatusOK, st.snapshotState())
	})

	mux.HandleFunc("GET /notion", func(w http.ResponseWriter, r *http.Request) {
		active, archived := st.snapshotNotion()
		writeJSONResponse(w, http.StatusOK, map[string]any{
			"active_pages":   active,
			"archived_pages": archived,
		})
	})

	mux.HandleFunc("GET /discord", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		msgs := append([]DiscordMessageRecord(nil), st.discordMessages...)
		st.mu.Unlock()
		if msgs == nil {
			msgs = []DiscordMessageRecord{}
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"messages": msgs})
	})

	mux.HandleFunc("GET /requests", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		reqs := append([]RequestRecord(nil), st.requests...)
		blocked := append([]string(nil), st.blockedHosts...)
		st.mu.Unlock()
		if reqs == nil {
			reqs = []RequestRecord{}
		}
		if blocked == nil {
			blocked = []string{}
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{
			"requests":      reqs,
			"blocked_hosts": blocked,
		})
	})

	mux.HandleFunc("POST /rie/enqueue", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			RequestID string `json:"request_id"`
			EventBody string `json:"event_body"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.RequestID == "" {
			req.RequestID = fmt.Sprintf("req-%d", time.Now().UnixNano())
		}
		if req.EventBody == "" {
			req.EventBody = defaultEventJSON
		}
		inv := &Invocation{
			RequestID: req.RequestID,
			EventBody: req.EventBody,
			Done:      make(chan struct{}),
		}
		st.mu.Lock()
		st.invocations[req.RequestID] = inv
		st.mu.Unlock()
		st.nextInvocations <- inv
		writeJSONResponse(w, http.StatusOK, map[string]string{"request_id": req.RequestID})
	})

	mux.HandleFunc("GET /rie/wait", func(w http.ResponseWriter, r *http.Request) {
		reqID := r.URL.Query().Get("request_id")
		timeoutMs, _ := strconv.Atoi(r.URL.Query().Get("timeout_ms"))
		if timeoutMs <= 0 {
			timeoutMs = 30000
		}
		st.mu.Lock()
		inv, ok := st.invocations[reqID]
		st.mu.Unlock()
		if !ok {
			http.Error(w, "unknown request_id", http.StatusNotFound)
			return
		}
		select {
		case <-inv.Done:
			st.mu.Lock()
			resp := map[string]any{
				"completed": true,
				"status":    inv.Status,
				"body":      inv.Body,
				"error":     inv.Error,
			}
			st.mu.Unlock()
			writeJSONResponse(w, http.StatusOK, resp)
		case <-time.After(time.Duration(timeoutMs) * time.Millisecond):
			writeJSONResponse(w, http.StatusOK, map[string]any{"completed": false})
		}
	})

	mux.HandleFunc("POST /shutdown", func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(w, http.StatusOK, map[string]string{"status": "shutting_down"})
		go func() {
			time.Sleep(25 * time.Millisecond)
			triggerShutdown()
		}()
	})

	return mux
}

func (st *ServerState) applySeed(payload SeedPayload) {
	st.mu.Lock()
	defer st.mu.Unlock()

	st.expectedEnv = map[string]string{
		"STEAM_USER_ID":         defaultSteamUID,
		"NOTION_API_KEY":        defaultNotionKey,
		"NOTION_DATABASE_ID":    defaultNotionDBID,
		"DISCORD_WEBHOOK_ID":    defaultWebhookID,
		"DISCORD_WEBHOOK_TOKEN": defaultWebhookTok,
	}
	for k, v := range payload.ExpectedEnv {
		st.expectedEnv[k] = v
	}

	st.steamWishlist = append([]uint64(nil), payload.SteamWishlist...)
	st.steamAppDetails = make(map[string]SteamAppDetailConfig, len(payload.SteamAppDetails))
	for k, v := range payload.SteamAppDetails {
		st.steamAppDetails[k] = v
	}

	st.notionActivePages = make(map[string]NotionPage)
	st.notionArchivedPages = make(map[string]NotionPage)
	for idx, p := range payload.NotionPages {
		if p.ID == "" {
			p.ID = fmt.Sprintf("page-seed-%03d", idx+1)
		}
		if p.Parent == nil {
			p.Parent = &NotionParent{
				Type:       "database_id",
				DatabaseID: st.expectedEnv["NOTION_DATABASE_ID"],
			}
		}
		if p.InTrash {
			st.notionArchivedPages[p.ID] = p
		} else {
			st.notionActivePages[p.ID] = p
		}
	}

	if payload.NotionPageSize > 0 {
		st.notionPageSize = payload.NotionPageSize
	} else {
		st.notionPageSize = defaultPageSize
	}

	st.faults = make(map[string]int, len(payload.Faults))
	for k, v := range payload.Faults {
		st.faults[k] = v
	}

	st.createdCounter = 0
	st.discordMessages = nil
	st.requests = nil
	st.blockedHosts = nil
}

func (st *ServerState) snapshotNotion() ([]NotionPage, []NotionPage) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return sortedPages(st.notionActivePages), sortedPages(st.notionArchivedPages)
}

func sortedPages(m map[string]NotionPage) []NotionPage {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]NotionPage, 0, len(keys))
	for _, k := range keys {
		out = append(out, m[k])
	}
	return out
}

func (st *ServerState) snapshotState() map[string]any {
	st.mu.Lock()
	defer st.mu.Unlock()
	msgs := append([]DiscordMessageRecord(nil), st.discordMessages...)
	if msgs == nil {
		msgs = []DiscordMessageRecord{}
	}
	reqs := append([]RequestRecord(nil), st.requests...)
	if reqs == nil {
		reqs = []RequestRecord{}
	}
	blocked := append([]string(nil), st.blockedHosts...)
	if blocked == nil {
		blocked = []string{}
	}
	return map[string]any{
		"notion_active_pages":   sortedPages(st.notionActivePages),
		"notion_archived_pages": sortedPages(st.notionArchivedPages),
		"discord_messages":      msgs,
		"requests":              reqs,
		"blocked_hosts":         blocked,
	}
}

func (st *ServerState) rieMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /2018-06-01/runtime/invocation/next", func(w http.ResponseWriter, r *http.Request) {
		select {
		case inv := <-st.nextInvocations:
			deadlineMs := time.Now().Add(2 * time.Minute).UnixMilli()
			w.Header().Set("Lambda-Runtime-Aws-Request-Id", inv.RequestID)
			w.Header().Set("Lambda-Runtime-Deadline-Ms", strconv.FormatInt(deadlineMs, 10))
			w.Header().Set("Lambda-Runtime-Invoked-Function-Arn", defaultLambdaARN)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, inv.EventBody)
		case <-r.Context().Done():
		}
	})

	mux.HandleFunc("POST /2018-06-01/runtime/invocation/{id}/response", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		bodyBytes, _ := io.ReadAll(r.Body)
		st.mu.Lock()
		if inv, ok := st.invocations[id]; ok {
			inv.Status = "succeeded"
			inv.Body = string(bodyBytes)
			select {
			case <-inv.Done:
			default:
				close(inv.Done)
			}
		}
		st.mu.Unlock()
		writeJSONResponse(w, http.StatusAccepted, map[string]string{"status": "OK"})
	})

	mux.HandleFunc("POST /2018-06-01/runtime/invocation/{id}/error", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		bodyBytes, _ := io.ReadAll(r.Body)
		st.mu.Lock()
		if inv, ok := st.invocations[id]; ok {
			inv.Status = "error"
			inv.Error = string(bodyBytes)
			select {
			case <-inv.Done:
			default:
				close(inv.Done)
			}
		}
		st.mu.Unlock()
		writeJSONResponse(w, http.StatusAccepted, map[string]string{"status": "OK"})
	})

	mux.HandleFunc("POST /2018-06-01/runtime/init/error", func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		st.mu.Lock()
		for _, inv := range st.invocations {
			if inv.Status == "" {
				inv.Status = "init_error"
				inv.Error = string(bodyBytes)
				select {
				case <-inv.Done:
				default:
					close(inv.Done)
				}
			}
		}
		st.mu.Unlock()
		writeJSONResponse(w, http.StatusAccepted, map[string]string{"status": "OK"})
	})

	return mux
}

func (st *ServerState) recordRequest(host, method, path, rawQuery string, statusCode int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.requests = append(st.requests, RequestRecord{
		Index:      len(st.requests) + 1,
		Timestamp:  time.Now().UTC().Format(time.RFC3339Nano),
		Host:       host,
		Method:     method,
		Path:       path,
		RawQuery:   rawQuery,
		StatusCode: statusCode,
	})
}

func (st *ServerState) externalAPIMux() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		status := st.dispatchExternalAPI(host, w, r)
		st.recordRequest(host, r.Method, r.URL.Path, r.URL.RawQuery, status)
	})
}

func (st *ServerState) dispatchExternalAPI(host string, w http.ResponseWriter, r *http.Request) int {
	switch host {
	case "api.steampowered.com":
		return st.handleSteamWishlist(w, r)
	case "store.steampowered.com":
		return st.handleSteamAppDetails(w, r)
	case "api.notion.com":
		return st.handleNotion(w, r)
	case "discord.com":
		return st.handleDiscord(w, r)
	default:
		http.Error(w, "unknown host", http.StatusNotFound)
		return http.StatusNotFound
	}
}

func (st *ServerState) handleSteamWishlist(w http.ResponseWriter, r *http.Request) int {
	if r.Method != http.MethodGet || r.URL.Path != "/IWishlistService/GetWishlist/v1/" {
		http.Error(w, "not found", http.StatusNotFound)
		return http.StatusNotFound
	}
	st.mu.Lock()
	faultCode := st.faults["steam_wishlist"]
	expectedSteamID := st.expectedEnv["STEAM_USER_ID"]
	wishlist := append([]uint64(nil), st.steamWishlist...)
	st.mu.Unlock()

	if faultCode != 0 {
		http.Error(w, "injected fault: steam_wishlist", faultCode)
		return faultCode
	}
	steamID := r.URL.Query().Get("steamid")
	if expectedSteamID != "" && steamID != expectedSteamID {
		http.Error(w, "unexpected steamid", http.StatusBadRequest)
		return http.StatusBadRequest
	}

	items := make([]map[string]any, 0, len(wishlist))
	for idx, appID := range wishlist {
		items = append(items, map[string]any{
			"appid":      appID,
			"priority":   idx,
			"date_added": 1714468758,
		})
	}
	writeJSONResponse(w, http.StatusOK, map[string]any{
		"response": map[string]any{
			"items": items,
		},
	})
	return http.StatusOK
}

func (st *ServerState) handleSteamAppDetails(w http.ResponseWriter, r *http.Request) int {
	if r.Method != http.MethodGet || r.URL.Path != "/api/appdetails/" {
		http.Error(w, "not found", http.StatusNotFound)
		return http.StatusNotFound
	}
	appID := r.URL.Query().Get("appids")
	if appID == "" {
		http.Error(w, "missing appids", http.StatusBadRequest)
		return http.StatusBadRequest
	}

	st.mu.Lock()
	faultCode := st.faults["steam_appdetails:"+appID]
	if faultCode == 0 {
		faultCode = st.faults["steam_appdetails"]
	}
	detail, ok := st.steamAppDetails[appID]
	st.mu.Unlock()

	if faultCode != 0 {
		http.Error(w, "injected fault: steam_appdetails", faultCode)
		return faultCode
	}
	if !ok {
		http.Error(w, "appdetails not seeded", http.StatusNotFound)
		return http.StatusNotFound
	}

	dataObj := map[string]any{
		"name": detail.Title,
		"release_date": map[string]any{
			"date": detail.ReleaseDate,
		},
	}
	if detail.FinalPrice != nil {
		dataObj["price_overview"] = map[string]any{
			"currency": "JPY",
			"final":    *detail.FinalPrice,
		}
	}
	writeJSONResponse(w, http.StatusOK, map[string]any{
		appID: map[string]any{
			"success": true,
			"data":    dataObj,
		},
	})
	return http.StatusOK
}

func (st *ServerState) handleNotion(w http.ResponseWriter, r *http.Request) int {
	st.mu.Lock()
	expectedKey := st.expectedEnv["NOTION_API_KEY"]
	expectedDBID := st.expectedEnv["NOTION_DATABASE_ID"]
	st.mu.Unlock()

	if r.Header.Get("Authorization") != "Bearer "+expectedKey {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return http.StatusUnauthorized
	}
	if r.Header.Get("Notion-Version") != notionAPIVersion {
		http.Error(w, "invalid Notion-Version header", http.StatusBadRequest)
		return http.StatusBadRequest
	}

	path := r.URL.Path
	if r.Method == http.MethodPost && strings.HasPrefix(path, "/v1/databases/") && strings.HasSuffix(path, "/query") {
		dbID := strings.TrimSuffix(strings.TrimPrefix(path, "/v1/databases/"), "/query")
		if dbID != expectedDBID {
			http.Error(w, "database not found", http.StatusNotFound)
			return http.StatusNotFound
		}
		var reqBody struct {
			StartCursor *string `json:"start_cursor"`
		}
		if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil && !errors.Is(err, io.EOF) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return http.StatusBadRequest
		}

		st.mu.Lock()
		faultCode := st.faults["notion_query"]
		if faultCode != 0 {
			st.mu.Unlock()
			http.Error(w, "injected fault: notion_query", faultCode)
			return faultCode
		}
		active := sortedPages(st.notionActivePages)
		pageSize := st.notionPageSize
		st.mu.Unlock()

		offset := 0
		if reqBody.StartCursor != nil && *reqBody.StartCursor != "" {
			parsed, err := strconv.Atoi(*reqBody.StartCursor)
			if err != nil || parsed < 0 {
				http.Error(w, "invalid start_cursor", http.StatusBadRequest)
				return http.StatusBadRequest
			}
			offset = parsed
		}
		if offset > len(active) {
			offset = len(active)
		}
		end := offset + pageSize
		var nextCursor *string
		hasMore := false
		if end < len(active) {
			nc := strconv.Itoa(end)
			nextCursor = &nc
			hasMore = true
		} else {
			end = len(active)
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{
			"object":      "list",
			"results":     active[offset:end],
			"next_cursor": nextCursor,
			"has_more":    hasMore,
		})
		return http.StatusOK
	}

	if r.Method == http.MethodPost && path == "/v1/pages" {
		var incoming NotionPage
		if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return http.StatusBadRequest
		}
		if incoming.Parent == nil || incoming.Parent.DatabaseID != expectedDBID {
			http.Error(w, "invalid parent.database_id", http.StatusBadRequest)
			return http.StatusBadRequest
		}

		st.mu.Lock()
		if faultCode := st.faults["notion_create"]; faultCode != 0 {
			st.mu.Unlock()
			http.Error(w, "injected fault: notion_create", faultCode)
			return faultCode
		}
		st.createdCounter++
		id := fmt.Sprintf("page-created-%03d", st.createdCounter)
		incoming.ID = id
		incoming.Parent.Type = "database_id"
		st.notionActivePages[id] = incoming
		st.mu.Unlock()

		writeJSONResponse(w, http.StatusOK, incoming)
		return http.StatusOK
	}

	if r.Method == http.MethodPatch && strings.HasPrefix(path, "/v1/pages/") {
		pageID := strings.TrimPrefix(path, "/v1/pages/")
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return http.StatusBadRequest
		}
		var rawMap map[string]json.RawMessage
		if err := json.Unmarshal(bodyBytes, &rawMap); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return http.StatusBadRequest
		}

		isTrash := false
		if trashRaw, ok := rawMap["in_trash"]; ok {
			_ = json.Unmarshal(trashRaw, &isTrash)
		}

		st.mu.Lock()
		if isTrash {
			if faultCode := st.faults["notion_delete"]; faultCode != 0 {
				st.mu.Unlock()
				http.Error(w, "injected fault: notion_delete", faultCode)
				return faultCode
			}
			page, ok := st.notionActivePages[pageID]
			if !ok {
				st.mu.Unlock()
				http.Error(w, "page not found", http.StatusNotFound)
				return http.StatusNotFound
			}
			delete(st.notionActivePages, pageID)
			page.InTrash = true
			st.notionArchivedPages[pageID] = page
			st.mu.Unlock()
			writeJSONResponse(w, http.StatusOK, page)
			return http.StatusOK
		}

		if faultCode := st.faults["notion_update"]; faultCode != 0 {
			st.mu.Unlock()
			http.Error(w, "injected fault: notion_update", faultCode)
			return faultCode
		}
		page, ok := st.notionActivePages[pageID]
		if !ok {
			st.mu.Unlock()
			http.Error(w, "page not found", http.StatusNotFound)
			return http.StatusNotFound
		}
		if propsRaw, ok := rawMap["properties"]; ok {
			page.Properties = propsRaw
		}
		st.notionActivePages[pageID] = page
		st.mu.Unlock()

		writeJSONResponse(w, http.StatusOK, page)
		return http.StatusOK
	}

	http.Error(w, "not found", http.StatusNotFound)
	return http.StatusNotFound
}

func (st *ServerState) handleDiscord(w http.ResponseWriter, r *http.Request) int {
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/api/webhooks/") {
		http.Error(w, "not found", http.StatusNotFound)
		return http.StatusNotFound
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/webhooks/"), "/")
	if len(parts) != 2 {
		http.Error(w, "not found", http.StatusNotFound)
		return http.StatusNotFound
	}
	webhookID, webhookToken := parts[0], parts[1]

	st.mu.Lock()
	faultCode := st.faults["discord_webhook"]
	expectedID := st.expectedEnv["DISCORD_WEBHOOK_ID"]
	expectedTok := st.expectedEnv["DISCORD_WEBHOOK_TOKEN"]
	st.mu.Unlock()

	if faultCode != 0 {
		http.Error(w, "injected fault: discord_webhook", faultCode)
		return faultCode
	}
	if webhookID != expectedID || webhookToken != expectedTok {
		http.Error(w, "invalid webhook credentials", http.StatusUnauthorized)
		return http.StatusUnauthorized
	}

	var body struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return http.StatusBadRequest
	}
	runeCount := utf8.RuneCountInString(body.Content)
	if runeCount > 2000 {
		http.Error(w, "discord content exceeds 2000 characters", http.StatusBadRequest)
		return http.StatusBadRequest
	}

	st.mu.Lock()
	st.discordMessages = append(st.discordMessages, DiscordMessageRecord{
		Index:     len(st.discordMessages) + 1,
		WebhookID: webhookID,
		Content:   body.Content,
		RuneCount: runeCount,
	})
	st.mu.Unlock()

	w.WriteHeader(http.StatusNoContent)
	return http.StatusNoContent
}

func writeJSONResponse(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func postSeedFile(ctrlAddr, seedPath string) error {
	var data []byte
	var err error
	if seedPath == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(seedPath)
	}
	if err != nil {
		return err
	}
	resp, err := http.Post("http://"+ctrlAddr+"/seed", "application/json", bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("seed returned %d: %s", resp.StatusCode, string(b))
	}
	return nil
}

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	runIDFlag := fs.String("run-id", "", "Verification run ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	runID, err := resolveRunID(*runIDFlag, false)
	if err != nil {
		return err
	}
	runDir := runDirFor(runID)

	checks := make(map[string]any)
	allOK := true
	record := func(name string, ok bool, detail string) {
		checks[name] = map[string]any{"ok": ok, "detail": detail}
		if !ok {
			allOK = false
		}
	}

	rs, err := readRunState(runDir)
	if err != nil {
		record("state_file", false, err.Error())
		_ = printJSON(map[string]any{"ok": false, "run_id": runID, "checks": checks})
		return errors.New("doctor check failed")
	}
	record("state_file", true, filepath.Join(runDir, "state.json"))

	pidBytes, err := os.ReadFile(filepath.Join(runDir, "harness.pid"))
	if err != nil {
		record("pid_alive", false, err.Error())
	} else {
		pid, convErr := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
		alive := convErr == nil && pid == rs.PID && isPIDAlive(pid)
		record("pid_alive", alive, fmt.Sprintf("pid=%d", pid))
	}

	client := &http.Client{Timeout: 2 * time.Second}
	healthResp, err := client.Get("http://" + rs.CtrlAddr + "/healthz")
	if err != nil {
		record("control_healthz", false, err.Error())
	} else {
		var h map[string]any
		_ = json.NewDecoder(healthResp.Body).Decode(&h)
		_ = healthResp.Body.Close()
		ok := healthResp.StatusCode == http.StatusOK &&
			h["run_id"] == rs.RunID &&
			h["binary_sha256"] == rs.BinarySHA256
		record("control_healthz", ok, fmt.Sprintf("status=%d ctrl=%s", healthResp.StatusCode, rs.CtrlAddr))
	}

	liveSHA, err := fileSHA256(rs.BinaryPath)
	if err != nil {
		record("binary_sha256", false, err.Error())
	} else {
		ok := liveSHA == rs.BinarySHA256
		record("binary_sha256", ok, liveSHA)
	}

	caBytes, err := os.ReadFile(rs.CAPath)
	if err != nil {
		record("ephemeral_ca", false, err.Error())
	} else {
		block, _ := pem.Decode(caBytes)
		var parseErr error
		if block == nil {
			parseErr = errors.New("empty PEM block")
		} else {
			_, parseErr = x509.ParseCertificate(block.Bytes)
		}
		record("ephemeral_ca", parseErr == nil, rs.CAPath)
	}

	proxyErr := probeProxyBlocked(rs.ProxyAddr)
	record("proxy_egress_blocked", proxyErr == nil, func() string {
		if proxyErr != nil {
			return proxyErr.Error()
		}
		return "CONNECT example.invalid:443 returned 403"
	}())

	_ = printJSON(map[string]any{
		"ok":      allOK,
		"run_id":  rs.RunID,
		"git_rev": rs.GitRev,
		"checks":  checks,
	})
	if !allOK {
		return errors.New("one or more doctor checks failed")
	}
	return nil
}

func probeProxyBlocked(proxyAddr string) error {
	conn, err := net.DialTimeout("tcp", proxyAddr, 2*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	reqStr := "CONNECT example.invalid:443 HTTP/1.1\r\nHost: example.invalid:443\r\nX-Doctor-Probe: 1\r\n\r\n"
	if _, err := io.WriteString(conn, reqStr); err != nil {
		return err
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		return fmt.Errorf("expected 403 Forbidden, got %d", resp.StatusCode)
	}
	return nil
}

func cmdSeed(args []string) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	runIDFlag := fs.String("run-id", "", "Verification run ID")
	fileFlag := fs.String("file", "", "Path to seed JSON file (or - for stdin)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *fileFlag == "" {
		return errors.New("--file is required")
	}
	runID, err := resolveRunID(*runIDFlag, false)
	if err != nil {
		return err
	}
	rs, err := readRunState(runDirFor(runID))
	if err != nil {
		return err
	}
	if err := postSeedFile(rs.CtrlAddr, *fileFlag); err != nil {
		return err
	}
	return printJSON(map[string]any{
		"status":    "seeded",
		"run_id":    runID,
		"seed_file": *fileFlag,
	})
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(val string) error {
	*s = append(*s, val)
	return nil
}

func cmdInvoke(args []string) error {
	fs := flag.NewFlagSet("invoke", flag.ContinueOnError)
	runIDFlag := fs.String("run-id", "", "Verification run ID")
	labelFlag := fs.String("label", "run", "Evidence label subdirectory")
	outFlag := fs.String("out", "", "Override output directory for evidence artifacts")
	eventFlag := fs.String("event", defaultEventJSON, "Lambda invocation event JSON")
	expectExitFlag := fs.Int("expect-exit", 0, "Expected exit code of the Lambda invocation")
	timeoutMsFlag := fs.Int("timeout-ms", 60000, "Invocation timeout in milliseconds")
	var envOverrides stringSliceFlag
	var envUnsets stringSliceFlag
	fs.Var(&envOverrides, "env", "Override env var KEY=VAL (repeatable)")
	fs.Var(&envUnsets, "unset", "Unset env var KEY (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	runID, err := resolveRunID(*runIDFlag, false)
	if err != nil {
		return err
	}
	rs, err := readRunState(runDirFor(runID))
	if err != nil {
		return err
	}

	outDir := strings.TrimSpace(*outFlag)
	if outDir == "" {
		outDir = filepath.Join(evidenceBaseFor(runID), *labelFlag)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}

	beforeState, err := fetchControlJSON(rs.CtrlAddr, "/state")
	if err != nil {
		return err
	}
	reqOffset := sliceLen(beforeState["requests"])
	blockedOffset := sliceLen(beforeState["blocked_hosts"])
	msgOffset := sliceLen(beforeState["discord_messages"])

	reqID := fmt.Sprintf("%s-%d", *labelFlag, time.Now().UnixNano())
	enqPayload, _ := json.Marshal(map[string]string{
		"request_id": reqID,
		"event_body": *eventFlag,
	})
	enqResp, err := http.Post("http://"+rs.CtrlAddr+"/rie/enqueue", "application/json", bytes.NewReader(enqPayload))
	if err != nil {
		return err
	}
	_ = enqResp.Body.Close()
	if enqResp.StatusCode != http.StatusOK {
		return fmt.Errorf("enqueue failed with status %d", enqResp.StatusCode)
	}

	envMap := map[string]string{
		"AWS_LAMBDA_RUNTIME_API": rs.RIEAddr,
		"HTTPS_PROXY":            "http://" + rs.ProxyAddr,
		"HTTP_PROXY":             "http://" + rs.ProxyAddr,
		"NO_PROXY":               "127.0.0.1,localhost",
		"SSL_CERT_FILE":          rs.CAPath,
		"STEAM_USER_ID":          defaultSteamUID,
		"NOTION_API_KEY":         defaultNotionKey,
		"NOTION_DATABASE_ID":     defaultNotionDBID,
		"DISCORD_WEBHOOK_ID":     defaultWebhookID,
		"DISCORD_WEBHOOK_TOKEN":  defaultWebhookTok,
		"TZ":                     "Asia/Tokyo",
	}
	if pathEnv := os.Getenv("PATH"); pathEnv != "" {
		envMap["PATH"] = pathEnv
	}
	for _, kv := range envOverrides {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("invalid --env %q, expected KEY=VAL", kv)
		}
		envMap[k] = v
	}
	for _, k := range envUnsets {
		delete(envMap, k)
	}

	envSlice := make([]string, 0, len(envMap))
	for k, v := range envMap {
		envSlice = append(envSlice, k+"="+v)
	}
	sort.Strings(envSlice)

	var stdoutBuf, stderrBuf bytes.Buffer
	proc := exec.Command(rs.BinaryPath)
	proc.Env = envSlice
	proc.Stdout = &stdoutBuf
	proc.Stderr = &stderrBuf
	if err := proc.Start(); err != nil {
		return fmt.Errorf("failed to start lambda binary: %w", err)
	}

	procDone := make(chan error, 1)
	go func() { procDone <- proc.Wait() }()

	type waitResult struct {
		Completed bool   `json:"completed"`
		Status    string `json:"status"`
		Body      string `json:"body"`
		Error     string `json:"error"`
	}
	rieDone := make(chan waitResult, 1)
	go func() {
		u := fmt.Sprintf("http://%s/rie/wait?request_id=%s&timeout_ms=%d", rs.CtrlAddr, url.QueryEscape(reqID), *timeoutMsFlag)
		client := &http.Client{Timeout: time.Duration(*timeoutMsFlag+2000) * time.Millisecond}
		resp, err := client.Get(u)
		if err != nil {
			rieDone <- waitResult{}
			return
		}
		defer resp.Body.Close()
		var wr waitResult
		_ = json.NewDecoder(resp.Body).Decode(&wr)
		rieDone <- wr
	}()

	outcome := "unknown"
	exitCode := -1
	var rieRes waitResult

	select {
	case wr := <-rieDone:
		rieRes = wr
		if wr.Completed && wr.Status == "succeeded" {
			outcome = "succeeded"
			exitCode = 0
			_ = proc.Process.Signal(syscall.SIGTERM)
			select {
			case <-procDone:
			case <-time.After(2 * time.Second):
				_ = proc.Process.Kill()
				<-procDone
			}
		} else if wr.Completed {
			outcome = wr.Status
			select {
			case waitErr := <-procDone:
				exitCode = extractExitCode(waitErr)
			case <-time.After(2 * time.Second):
				_ = proc.Process.Kill()
				exitCode = extractExitCode(<-procDone)
			}
		} else {
			outcome = "timeout"
			_ = proc.Process.Kill()
			exitCode = extractExitCode(<-procDone)
		}
	case waitErr := <-procDone:
		exitCode = extractExitCode(waitErr)
		outcome = "exited"
		select {
		case wr := <-rieDone:
			rieRes = wr
			if wr.Completed && wr.Status != "" {
				outcome = wr.Status
			}
		case <-time.After(100 * time.Millisecond):
		}
	}

	stateData, err := fetchControlJSON(rs.CtrlAddr, "/state")
	if err != nil {
		return err
	}

	_ = os.WriteFile(filepath.Join(outDir, "stdout.log"), stdoutBuf.Bytes(), 0o644)
	_ = os.WriteFile(filepath.Join(outDir, "stderr.log"), stderrBuf.Bytes(), 0o644)
	_ = writeJSONAtomic(filepath.Join(outDir, "requests.json"), map[string]any{
		"requests":      sliceFrom(stateData["requests"], reqOffset),
		"blocked_hosts": sliceFrom(stateData["blocked_hosts"], blockedOffset),
	})
	_ = writeJSONAtomic(filepath.Join(outDir, "notion-state.json"), map[string]any{
		"active_pages":   stateData["notion_active_pages"],
		"archived_pages": stateData["notion_archived_pages"],
	})
	_ = writeJSONAtomic(filepath.Join(outDir, "discord-messages.json"), map[string]any{
		"messages": sliceFrom(stateData["discord_messages"], msgOffset),
	})

	summary := map[string]any{
		"run_id":        rs.RunID,
		"label":         *labelFlag,
		"request_id":    reqID,
		"git_rev":       rs.GitRev,
		"binary_sha256": rs.BinarySHA256,
		"outcome":       outcome,
		"exit_code":     exitCode,
		"expect_exit":   *expectExitFlag,
		"rie_status":    rieRes.Status,
		"rie_error":     rieRes.Error,
		"evidence_dir":  outDir,
	}
	_ = writeJSONAtomic(filepath.Join(outDir, "summary.json"), summary)

	if err := printJSON(summary); err != nil {
		return err
	}
	if exitCode != *expectExitFlag {
		return fmt.Errorf("expected exit code %d, got %d (evidence saved in %s)", *expectExitFlag, exitCode, outDir)
	}
	return nil
}

func sliceLen(v any) int {
	arr, ok := v.([]any)
	if !ok {
		return 0
	}
	return len(arr)
}

func sliceFrom(v any, offset int) []any {
	arr, ok := v.([]any)
	if !ok || offset >= len(arr) {
		return []any{}
	}
	if offset < 0 {
		offset = 0
	}
	return arr[offset:]
}

func extractExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return 1
}

func fetchControlJSON(ctrlAddr, path string) (map[string]any, error) {
	resp, err := http.Get("http://" + ctrlAddr + path)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("GET %s returned %d: %s", path, resp.StatusCode, string(b))
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func cmdControlGet(name, path string, args []string) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	runIDFlag := fs.String("run-id", "", "Verification run ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	runID, err := resolveRunID(*runIDFlag, false)
	if err != nil {
		return err
	}
	rs, err := readRunState(runDirFor(runID))
	if err != nil {
		return err
	}
	data, err := fetchControlJSON(rs.CtrlAddr, path)
	if err != nil {
		return err
	}
	return printJSON(data)
}

func cmdCleanup(args []string) error {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	runIDFlag := fs.String("run-id", "", "Verification run ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	runID, err := resolveRunID(*runIDFlag, false)
	if err != nil {
		return err
	}
	runDir := runDirFor(runID)

	pid := 0
	if pidBytes, err := os.ReadFile(filepath.Join(runDir, "harness.pid")); err == nil {
		pid, _ = strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	}
	if rs, err := readRunState(runDir); err == nil {
		if pid == 0 {
			pid = rs.PID
		}
		if rs.CtrlAddr != "" {
			client := &http.Client{Timeout: 1 * time.Second}
			resp, err := client.Post("http://"+rs.CtrlAddr+"/shutdown", "application/json", nil)
			if err == nil {
				_ = resp.Body.Close()
			}
		}
	}

	if pid > 0 && isPIDAlive(pid) {
		_ = syscall.Kill(pid, syscall.SIGTERM)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && isPIDAlive(pid) {
			time.Sleep(50 * time.Millisecond)
		}
		if isPIDAlive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}

	if err := os.RemoveAll(runDir); err != nil {
		return err
	}

	return printJSON(map[string]any{
		"status":                 "cleaned",
		"run_id":                 runID,
		"stopped_pid":            pid,
		"removed_run_dir":        runDir,
		"preserved_evidence_dir": evidenceBaseFor(runID),
	})
}
