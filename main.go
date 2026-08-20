package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const monitorPort = 9527

var scanMu sync.Mutex

type Service struct {
	Name                 string `json:"name"`
	URL                  string `json:"url"`
	Port                 int    `json:"port"`
	PID                  int    `json:"pid"`
	PPID                 int    `json:"ppid"`
	Path                 string `json:"path"`
	Command              string `json:"command"`
	Category             string `json:"category"`
	GitRoot              string `json:"git_root"`
	GitRemote            string `json:"git_remote"`
	GitHost              string `json:"git_host"`
	Project              string `json:"project"`
	GitURL               string `json:"git_url"`
	ParentProject        string `json:"parent_project"`
	ParentGitRoot        string `json:"parent_git_root"`
	ParentServiceName    string `json:"parent_service_name"`
	ParentServiceProject string `json:"parent_service_project"`
	LogAvailable         bool   `json:"log_available"`
	LogFile              string `json:"log_file"`
}

type Status struct {
	Service
	ProcessOnline bool   `json:"process_online"`
	HTTPOnline    bool   `json:"http_online"`
	HTTPChecked   bool   `json:"http_checked"`
	Online        bool   `json:"online"`
	CPU           string `json:"cpu"`
	Memory        string `json:"memory"`
	Uptime        string `json:"uptime"`
	ResponseMS    int64  `json:"response_ms"`
	CheckedAt     string `json:"checked_at"`
}

type ProcessInfo struct {
	PID, PPID           int
	Name, Command, Path string
	Port                int
}

type LogResponse struct {
	PID       int      `json:"pid"`
	Available bool     `json:"available"`
	File      string   `json:"file,omitempty"`
	Lines     []string `json:"lines,omitempty"`
	Message   string   `json:"message,omitempty"`
}

func main() {
	mux := http.NewServeMux()

	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", 405)
			return
		}
		scanMu.Lock()
		defer scanMu.Unlock()
		writeJSON(w, discoverStatuses())
	})

	mux.HandleFunc("/api/logs/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", 405)
			return
		}
		pid, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/api/logs/"))
		if err != nil || pid <= 0 {
			http.Error(w, "invalid pid", 400)
			return
		}
		lines := 100
		if v, err := strconv.Atoi(r.URL.Query().Get("lines")); err == nil && v > 0 {
			lines = min(v, 500)
		}
		writeJSON(w, readLogs(pid, lines))
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		exe, err := os.Executable()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		indexPath := filepath.Join(filepath.Dir(exe), "web", "index.html")
		if _, err := os.Stat(indexPath); err != nil {
			http.Error(w, "web/index.html not found: "+indexPath, 500)
			return
		}
		http.ServeFile(w, r, indexPath)
	})

	address := fmt.Sprintf("127.0.0.1:%d", monitorPort)
	fmt.Println("===================================")
	fmt.Println(" Local Services Monitor")
	fmt.Println("===================================")
	fmt.Printf(" Dashboard : http://%s\n", address)
	fmt.Printf(" API       : http://%s/api/status\n", address)
	fmt.Println(" Background scan: OFF")
	fmt.Println(" Scan trigger   : HTTP request")
	fmt.Println("===================================")

	server := &http.Server{Addr: address, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		panic(err)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func discoverStatuses() []Status {
	services := discoverServices()
	result := make([]Status, len(services))
	var wg sync.WaitGroup
	for i, s := range services {
		wg.Add(1)
		go func(i int, s Service) { defer wg.Done(); result[i] = probe(s) }(i, s)
	}
	wg.Wait()
	sort.Slice(result, func(i, j int) bool {
		if result[i].ProcessOnline != result[j].ProcessOnline {
			return result[i].ProcessOnline
		}
		if result[i].Category != result[j].Category {
			return result[i].Category < result[j].Category
		}
		return result[i].Port < result[j].Port
	})
	return result
}

func discoverServices() []Service {
	processes := discoverProcesses()
	services := make([]Service, 0, len(processes))
	for _, p := range processes {
		if p.Port == monitorPort || p.PID <= 0 {
			continue
		}
		s := Service{Name: p.Name, Port: p.Port, PID: p.PID, PPID: p.PPID, Path: p.Path, Command: p.Command, URL: fmt.Sprintf("http://127.0.0.1:%d", p.Port)}
		if s.Name == "" {
			s.Name = fmt.Sprintf("PID %d", s.PID)
		}
		if shouldIgnoreService(s) {
			continue
		}
		enrichGitInfo(&s)
		s.Category = classifyService(s)
		findLogFile(&s)
		services = append(services, s)
	}
	services = deduplicateServices(services)
	linkChildServices(services)
	return services
}

func linkChildServices(services []Service) {
	pidToIndex := map[int]int{}
	for i, s := range services {
		if s.PID > 0 {
			pidToIndex[s.PID] = i
		}
	}
	for i := range services {
		child := &services[i]
		parentIdx, ok := pidToIndex[child.PPID]
		if !ok {
			continue
		}
		parent := &services[parentIdx]
		child.ParentServiceName = parent.Name
		child.ParentServiceProject = parent.Project
		if parent.ParentServiceProject != "" {
			child.ParentServiceProject = parent.ParentServiceProject
		}
		if child.GitRoot == "" && parent.GitRoot != "" {
			child.GitRoot, parent.GitRemote, parent.GitHost, parent.Project, parent.GitURL = parent.GitRoot, parent.GitRemote, parent.GitHost, parent.Project, parent.GitURL
		}
		if child.ParentGitRoot == "" && parent.GitRoot != "" {
			child.ParentGitRoot, parent.ParentProject = parent.GitRoot, parent.Project
		}
	}
}

func shouldIgnoreService(s Service) bool {
	name := strings.ToLower(strings.TrimSpace(s.Name))
	path := strings.ToLower(strings.TrimSpace(s.Path))
	cmd := strings.ToLower(strings.TrimSpace(s.Command))
	combined := name + " " + path + " " + cmd
	for _, x := range []string{"google chrome", "chrome helper", "/applications/google chrome.app/", "code helper", "/applications/visual studio code.app/", "visual studio code"} {
		if strings.Contains(combined, x) {
			return true
		}
	}
	for _, x := range []string{"/system/", "/system/library/", "/usr/libexec/", "/usr/sbin/", "/usr/bin/"} {
		if strings.HasPrefix(path, x) || strings.Contains(cmd, x) {
			return true
		}
	}
	for _, x := range []string{"controlcenter", "rapportd", "ckg_server", "sharingd", "distnoted", "coreservicesd", "launchservicesd", "loginwindow", "notifyd", "cfprefsd", "runningboardd", "powerd", "opendirectoryd", "configd", "securityd", "networkserviceproxy", "kernel_task", "mds", "mdworker", "mdworker_shared", "fseventsd", "corespeechd", "usbmuxd", "syslogd", "airportd"} {
		if name == x {
			return true
		}
	}
	if name == "adb" || strings.HasPrefix(name, "adb ") || strings.Contains(cmd, "fork-server server") {
		return true
	}
	return false
}

func isDevelopmentService(s Service) bool {
	combined := strings.ToLower(s.Name + " " + s.Command)
	for _, x := range []string{"adb", "fork-server", "google chrome", "chrome helper", "code helper", "controlcenter", "rapportd", "ckg_server", "clash-verge"} {
		if strings.Contains(combined, x) {
			return false
		}
	}
	for _, x := range []string{"python", "node", "npm", "pnpm", "yarn", "uvicorn", "gunicorn", "flask", "django", "fastapi", "hermes", "next", "vite", "webpack", "express", "gin", "fiber", "echo", "ds2api", "go run", "java"} {
		if strings.Contains(combined, x) {
			return true
		}
	}
	return strings.Contains(s.Path, "/workspace/")
}

func enrichGitInfo(s *Service) {
	if s.Path == "" || s.Path == "-" {
		return
	}
	root := findGitRoot(s.Path)
	if root != "" {
		setGit(s, root, false)
		return
	}
	if !isDevelopmentService(*s) {
		return
	}
	parent := findParentGitRoot(s.Path)
	if parent == "" {
		return
	}
	s.ParentGitRoot = parent
	remote := gitRemote(parent)
	if remote != "" {
		host, project := parseGitRemote(remote)
		s.GitRemote = remote
		s.GitHost = host
		s.ParentProject = project
	}
	if s.ParentProject == "" {
		s.ParentProject = filepath.Base(parent)
	}
}

func setGit(s *Service, root string, parent bool) {
	remote := gitRemote(root)
	host, project := parseGitRemote(remote)
	if parent {
		s.ParentGitRoot = root
		s.ParentProject = project
		return
	}
	s.GitRoot = root
	s.GitRemote = remote
	s.GitHost = host
	s.Project = project
	s.GitURL = gitRemoteToURL(remote)
	if s.Project == "" {
		s.Project = filepath.Base(root)
	}
}

func findGitRoot(path string) string {
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if !info.IsDir() {
		path = filepath.Dir(path)
	}
	out, err := runCommand("git", "-C", path, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}
func findParentGitRoot(path string) string {
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if !info.IsDir() {
		path = filepath.Dir(path)
	}
	for {
		if root := findGitRoot(path); root != "" {
			return root
		}
		parent := filepath.Dir(path)
		if parent == path {
			break
		}
		path = parent
	}
	return ""
}
func gitRemote(root string) string {
	out, err := runCommand("git", "-C", root, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}
func parseGitRemote(remote string) (string, string) {
	remote = strings.TrimSuffix(strings.TrimSpace(remote), ".git")
	if strings.HasPrefix(remote, "https://") || strings.HasPrefix(remote, "http://") {
		remote = strings.TrimPrefix(strings.TrimPrefix(remote, "https://"), "http://")
		p := strings.Split(remote, "/")
		if len(p) >= 3 {
			return p[0], strings.Join(p[1:], "/")
		}
	}
	if strings.HasPrefix(remote, "git@") {
		remote = strings.TrimPrefix(remote, "git@")
		p := strings.SplitN(remote, ":", 2)
		if len(p) == 2 {
			return p[0], strings.Trim(p[1], "/")
		}
	}
	return "", ""
}
func gitRemoteToURL(remote string) string {
	host, project := parseGitRemote(remote)
	if host == "" || project == "" {
		return ""
	}
	if strings.Contains(host, "github.com") {
		return "https://github.com/" + project
	}
	if strings.Contains(host, "gitlab") {
		return "https://" + host + "/" + project
	}
	if strings.Contains(host, "gitee.com") {
		return "https://gitee.com/" + project
	}
	return "https://" + host + "/" + project
}
func classifyService(s Service) string {
	if s.GitRoot != "" {
		switch {
		case strings.Contains(s.GitHost, "github.com"):
			return "GitHub"
		case strings.Contains(s.GitHost, "gitlab"):
			return "GitLab"
		case strings.Contains(s.GitHost, "gitee"):
			return "Gitee"
		default:
			return "Git"
		}
	}
	if s.ParentGitRoot != "" {
		return "Project"
	}
	combined := strings.ToLower(s.Command + " " + s.Name)
	switch {
	case strings.Contains(combined, "mihomo") || strings.Contains(combined, "clash"):
		return "Proxy"
	case strings.Contains(combined, "python"):
		return "Python"
	case strings.Contains(combined, "node"):
		return "Node"
	case strings.Contains(combined, "java"):
		return "Java"
	case strings.Contains(combined, "docker"):
		return "Docker"
	case strings.Contains(combined, " go "):
		return "Go"
	default:
		return "Other"
	}
}

func shouldProbeHTTP(s Service) bool {
	combined := strings.ToLower(s.Name + " " + s.Command)
	for _, x := range []string{"adb", "fork-server", "mihomo", "clash", "ssh", "mysql", "postgres", "redis"} {
		if strings.Contains(combined, x) {
			return false
		}
	}
	for _, x := range []string{"node", "python", "uvicorn", "gunicorn", "flask", "django", "fastapi", "hermes", "next", "vite", "webpack", "gin", "fiber", "echo", "express", "server", "http", "api"} {
		if strings.Contains(combined, x) {
			return true
		}
	}
	return s.GitRoot != ""
}
func probe(s Service) Status {
	st := Status{Service: s, ProcessOnline: processExists(s.PID), CheckedAt: time.Now().Format(time.RFC3339)}
	st.Uptime = processUptime(s.PID)
	st.CPU, st.Memory = processStats(s.PID)
	if shouldProbeHTTP(s) {
		st.HTTPChecked = true
		start := time.Now()
		client := &http.Client{Timeout: 1500 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Get(s.URL)
		if err == nil {
			resp.Body.Close()
			st.HTTPOnline = true
			st.ResponseMS = time.Since(start).Milliseconds()
		}
	}
	st.Online = st.ProcessOnline
	return st
}

func processExists(pid int) bool {
	if pid <= 0 {
		return false
	}
	return runCommandErr("kill", "-0", strconv.Itoa(pid)) == nil
}
func processStats(pid int) (string, string) {
	out, err := runCommand("ps", "-p", strconv.Itoa(pid), "-o", "%cpu=,%mem=,rss=")
	if err != nil {
		return "-", "-"
	}
	f := strings.Fields(out)
	if len(f) < 3 {
		return "-", "-"
	}
	rss, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil {
		return f[0] + "%", f[1] + "%"
	}
	return f[0] + "%", formatMemory(rss * 1024)
}
func formatMemory(b int64) string {
	switch {
	case b < 1024:
		return fmt.Sprintf("%d B", b)
	case b < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(b)/1024)
	case b < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(b)/(1024*1024))
	default:
		return fmt.Sprintf("%.2f GB", float64(b)/(1024*1024*1024))
	}
}
func processUptime(pid int) string {
	out, err := runCommand("ps", "-p", strconv.Itoa(pid), "-o", "etime=")
	if err != nil {
		return "-"
	}
	return strings.TrimSpace(out)
}
func processPPID(pid int) int {
	out, err := runCommand("ps", "-p", strconv.Itoa(pid), "-o", "ppid=")
	if err != nil {
		return 0
	}
	v, _ := strconv.Atoi(strings.TrimSpace(out))
	return v
}
func processCommand(pid int) string {
	out, err := runCommand("ps", "-p", strconv.Itoa(pid), "-o", "command=")
	if err != nil || strings.TrimSpace(out) == "" {
		return "-"
	}
	return strings.TrimSpace(out)
}
func processPath(pid int) string {
	if runtime.GOOS == "darwin" {
		out, err := runCommand("lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn")
		if err != nil {
			return "-"
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "n") && len(line) > 1 {
				return strings.TrimSpace(line[1:])
			}
		}
	}
	if runtime.GOOS == "linux" {
		out, err := runCommand("readlink", "/proc/"+strconv.Itoa(pid)+"/cwd")
		if err == nil && strings.TrimSpace(out) != "" {
			return strings.TrimSpace(out)
		}
	}
	return "-"
}
func extractPort(address string) int {
	address = strings.TrimSpace(address)
	if _, port, err := netSplitHostPort(address); err == nil {
		p, _ := strconv.Atoi(port)
		return p
	}
	if i := strings.LastIndex(address, ":"); i >= 0 {
		p, _ := strconv.Atoi(strings.TrimSpace(address[i+1:]))
		return p
	}
	return 0
}

// net.SplitHostPort without importing net for the common lsof formats.
func netSplitHostPort(s string) (string, string, error) {
	i := strings.LastIndex(s, ":")
	if i < 0 {
		return "", "", fmt.Errorf("no port")
	}
	host := s[:i]
	port := s[i+1:]
	if strings.Contains(port, " ") {
		return "", "", fmt.Errorf("bad port")
	}
	return host, port, nil
}

func discoverProcesses() []ProcessInfo {
	if runtime.GOOS != "darwin" {
		return discoverProcessesGeneric()
	}
	out, err := runCommand("lsof", "-nP", "-iTCP", "-sTCP:LISTEN", "-Fpcn")
	if err != nil {
		return nil
	}
	var result []ProcessInfo
	var pid, port int
	var name string
	valid := false
	flush := func() {
		if valid && pid > 0 && port > 0 {
			result = append(result, ProcessInfo{PID: pid, PPID: processPPID(pid), Name: name, Command: processCommand(pid), Path: processPath(pid), Port: port})
		}
		valid = false
	}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		switch line[0] {
		case 'p':
			flush()
			v, e := strconv.Atoi(line[1:])
			if e != nil {
				continue
			}
			pid = v
			name = ""
			port = 0
			valid = true
		case 'c':
			name = strings.TrimSpace(line[1:])
		case 'n':
			if p := extractPort(line[1:]); p > 0 {
				port = p
			}
		}
	}
	flush()
	return deduplicateProcesses(result)
}
func discoverProcessesGeneric() []ProcessInfo { return nil }
func deduplicateProcesses(in []ProcessInfo) []ProcessInfo {
	seen := map[string]bool{}
	out := make([]ProcessInfo, 0, len(in))
	for _, p := range in {
		k := fmt.Sprintf("%d:%d", p.PID, p.Port)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, p)
	}
	return out
}
func deduplicateServices(in []Service) []Service {
	seen := map[string]bool{}
	out := make([]Service, 0, len(in))
	for _, s := range in {
		k := fmt.Sprintf("%d:%d", s.PID, s.Port)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
	}
	return out
}

func runCommand(name string, args ...string) (string, error) {
	c := exec.Command(name, args...)
	out, err := c.Output()
	return string(out), err
}
func runCommandErr(name string, args ...string) error {
	c := exec.Command(name, args...)
	return c.Run()
}

func findLogFile(s *Service) {
	if s.Path == "" || s.Path == "-" {
		return
	}
	candidates := []string{
		filepath.Join(s.Path, "logs", s.Name+".log"),
		filepath.Join(s.Path, "logs", "app.log"),
		filepath.Join(s.Path, "logs", "server.log"),
		filepath.Join(s.Path, "log", "app.log"),
		filepath.Join(s.Path, "log", "server.log"),
		filepath.Join(s.Path, "app.log"),
		filepath.Join(s.Path, "server.log"),
	}
	for _, f := range candidates {
		if info, err := os.Stat(f); err == nil && !info.IsDir() {
			s.LogAvailable = true
			s.LogFile = f
			return
		}
	}
}

func readLogs(pid, lines int) LogResponse {
	services := discoverServices()
	for _, s := range services {
		if s.PID != pid {
			continue
		}
		if !s.LogAvailable || s.LogFile == "" {
			return LogResponse{PID: pid, Available: false, Message: "该进程不是由 Monitor 启动，且项目目录未发现可读取的日志文件。外部进程的 stdout/stderr 无法可靠地被 Monitor 直接读取。"}
		}
		content, err := tailFile(s.LogFile, lines)
		if err != nil {
			return LogResponse{PID: pid, Available: false, File: s.LogFile, Message: err.Error()}
		}
		return LogResponse{PID: pid, Available: true, File: s.LogFile, Lines: content}
	}
	return LogResponse{PID: pid, Available: false, Message: "服务不存在或已经退出。"}
}

func tailFile(path string, n int) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	all := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(all) > 0 && all[len(all)-1] == "" {
		all = all[:len(all)-1]
	}
	if n > len(all) {
		n = len(all)
	}
	return all[len(all)-n:], nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}