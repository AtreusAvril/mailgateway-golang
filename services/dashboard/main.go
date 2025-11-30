package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"
)

// --- CONFIG ---
const (
	DBConn    = "postgres://user:pass@127.0.0.1:5432/maildb"
	RedisAddr = "127.0.0.1:6379"
	QueueName = "queue:email_outbound"
)

var SecretKey = []byte("IniKunciRahasia32BytePanjangnya!")

var db *pgxpool.Pool
var rdb *redis.Client
var tmpl *template.Template

// --- STRUCTS ---
type PageData struct {
	Page, Query, Error, Success string
	Logs                        []LogEntry
	Senders                     []SenderEntry
	Admins                      []AdminEntry
	QueueSize                   int64
	CurrentUserRole             string
}

type AdminEntry struct {
	Username  string
	Role      string
	CreatedAt time.Time
}
type LogEntry struct {
	Sender, Recipient, Subject, Status, ErrorMessage string
	LatencyMs                                        int
	SentAt                                           time.Time
}
type SenderEntry struct {
	Email, AppName string
	AllowedIPs     []string
	RateLimit      int
}
type StatsData struct {
	Labels     []string  `json:"labels"`
	Success    []int     `json:"success"`
	Failed     []int     `json:"failed"`
	AvgLatency []float64 `json:"avgLatency"`
}

func main() {
	if envKey := os.Getenv("APP_SECRET"); len(envKey) == 32 {
		SecretKey = []byte(envKey)
	}

	var err error
	db, err = pgxpool.New(context.Background(), DBConn)
	if err != nil {
		log.Fatal(err)
	}
	rdb = redis.NewClient(&redis.Options{Addr: RedisAddr})

	seedAdmin() // Auto create superadmin if empty
	tmpl = template.Must(template.ParseFiles("dashboard.html"))

	// Routes Public & View
	http.HandleFunc("/", authMiddleware(handleDashboard))
	http.HandleFunc("/logs", authMiddleware(handleLogs))
	http.HandleFunc("/senders", authMiddleware(handleSenders))

	// Routes Operator & Superadmin (Manage Senders)
	http.HandleFunc("/sender/add", authMiddleware(requireOperatorOrSuper(handleAddSender)))
	http.HandleFunc("/sender/update-pass", authMiddleware(requireOperatorOrSuper(handleUpdatePass)))
	http.HandleFunc("/sender/update-ips", authMiddleware(requireOperatorOrSuper(handleUpdateIPs)))
	http.HandleFunc("/sender/update-limit", authMiddleware(requireOperatorOrSuper(handleUpdateLimit)))
	http.HandleFunc("/sender/delete", authMiddleware(requireOperatorOrSuper(handleDeleteSender)))

	// Routes Superadmin Only (Manage Admins)
	http.HandleFunc("/admins", authMiddleware(requireSuperadmin(handleAdmins)))
	http.HandleFunc("/admin/add", authMiddleware(requireSuperadmin(handleAddAdmin)))
	http.HandleFunc("/admin/delete", authMiddleware(requireSuperadmin(handleDeleteAdmin)))

	// API & Auth
	http.HandleFunc("/api/stats", authMiddleware(handleAPIStats))
	http.HandleFunc("/api/top-senders", authMiddleware(handleAPITopSenders))
	http.HandleFunc("/login", handleLogin)
	http.HandleFunc("/logout", handleLogout)

	log.Println("📊 Monitoring Dashboard running on :8081")
	log.Fatal(http.ListenAndServe(":8081", nil))
}

// --- MIDDLEWARE CEK ROLE ---
func requireSuperadmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		role := getCurrentUserRole(r)
		if role != "superadmin" {
			http.Error(w, "Forbidden: Superadmin only", 403)
			return
		}
		next(w, r)
	}
}

func requireOperatorOrSuper(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		role := getCurrentUserRole(r)
		if role != "superadmin" && role != "operator" {
			http.Error(w, "Forbidden: Operator/Superadmin only", 403)
			return
		}
		next(w, r)
	}
}

func getCurrentUserRole(r *http.Request) string {
	c, err := r.Cookie("session_user")
	if err != nil {
		return ""
	}
	var role string
	err = db.QueryRow(context.Background(), "SELECT role FROM dashboard_admins WHERE username=$1", c.Value).Scan(&role)
	if err != nil {
		return "user"
	}
	return role
}

// --- HANDLERS ---
func handleDashboard(w http.ResponseWriter, r *http.Request) {
	queueSize, _ := rdb.LLen(context.Background(), QueueName).Result()
	render(w, PageData{Page: "dashboard", QueueSize: queueSize, CurrentUserRole: getCurrentUserRole(r)})
}
func handleLogs(w http.ResponseWriter, r *http.Request) {
	rows, _ := db.Query(context.Background(), "SELECT sent_at, sender, recipient, status, error_message, latency_ms FROM email_logs ORDER BY id DESC LIMIT 50")
	var logs []LogEntry
	for rows.Next() {
		var l LogEntry
		rows.Scan(&l.SentAt, &l.Sender, &l.Recipient, &l.Status, &l.ErrorMessage, &l.LatencyMs)
		logs = append(logs, l)
	}
	render(w, PageData{Page: "logs", Logs: logs, CurrentUserRole: getCurrentUserRole(r)})
}
func handleSenders(w http.ResponseWriter, r *http.Request) {
	rows, _ := db.Query(context.Background(), "SELECT email, allowed_ips, app_name, rate_limit FROM senders ORDER BY app_name")
	var senders []SenderEntry
	for rows.Next() {
		var s SenderEntry
		rows.Scan(&s.Email, &s.AllowedIPs, &s.AppName, &s.RateLimit)
		senders = append(senders, s)
	}
	render(w, PageData{Page: "senders", Senders: senders, CurrentUserRole: getCurrentUserRole(r)})
}
func handleAdmins(w http.ResponseWriter, r *http.Request) {
	rows, _ := db.Query(context.Background(), "SELECT username, role, created_at FROM dashboard_admins ORDER BY username")
	var admins []AdminEntry
	for rows.Next() {
		var a AdminEntry
		rows.Scan(&a.Username, &a.Role, &a.CreatedAt)
		admins = append(admins, a)
	}
	render(w, PageData{Page: "admins", Admins: admins, CurrentUserRole: getCurrentUserRole(r)})
}
func handleAddAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Redirect(w, r, "/admins", 302)
		return
	}
	user := r.FormValue("username")
	pass := r.FormValue("password")
	role := r.FormValue("role")
	hash, _ := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	db.Exec(context.Background(), "INSERT INTO dashboard_admins (username, password_hash, role) VALUES ($1, $2, $3)", user, string(hash), role)
	http.Redirect(w, r, "/admins", 302)
}
func handleDeleteAdmin(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Query().Get("username")
	if target != "admin" {
		db.Exec(context.Background(), "DELETE FROM dashboard_admins WHERE username=$1", target)
	}
	http.Redirect(w, r, "/admins", 302)
}

// CRUD SENDER
func handleAddSender(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Redirect(w, r, "/senders", 302)
		return
	}
	email := r.FormValue("email")
	rawPass := r.FormValue("password")
	appName := r.FormValue("app_name")
	ipsRaw := r.FormValue("ips")
	rateLimit := r.FormValue("rate_limit")
	encPass, _ := encrypt(rawPass)
	ips := strings.Split(ipsRaw, ",")
	for i := range ips {
		ips[i] = strings.TrimSpace(ips[i])
	}
	_, err := db.Exec(context.Background(), "INSERT INTO senders (email, smtp_password, allowed_ips, app_name, rate_limit) VALUES ($1, $2, $3, $4, $5)", email, encPass, ips, appName, rateLimit)
	if err != nil {
		render(w, PageData{Page: "senders", Error: "DB Error: " + err.Error()})
	} else {
		http.Redirect(w, r, "/senders", 302)
	}
}
func handleUpdatePass(w http.ResponseWriter, r *http.Request) {
	email := r.FormValue("email")
	newPass := r.FormValue("new_pass")
	encPass, _ := encrypt(newPass)
	rdb.Del(context.Background(), "sender:"+email)
	db.Exec(context.Background(), "UPDATE senders SET smtp_password=$1 WHERE email=$2", encPass, email)
	http.Redirect(w, r, "/senders", 302)
}
func handleUpdateIPs(w http.ResponseWriter, r *http.Request) {
	email := r.FormValue("email")
	ipsRaw := r.FormValue("ips")
	rdb.Del(context.Background(), "sender:"+email)
	temp := strings.Split(ipsRaw, ",")
	var ips []string
	for _, t := range temp {
		if clean := strings.TrimSpace(t); clean != "" {
			ips = append(ips, clean)
		}
	}
	db.Exec(context.Background(), "UPDATE senders SET allowed_ips=$1 WHERE email=$2", ips, email)
	http.Redirect(w, r, "/senders", 302)
}
func handleUpdateLimit(w http.ResponseWriter, r *http.Request) {
	email := r.FormValue("email")
	limit := r.FormValue("rate_limit")
	rdb.Del(context.Background(), "sender:"+email)
	db.Exec(context.Background(), "UPDATE senders SET rate_limit=$1 WHERE email=$2", limit, email)
	http.Redirect(w, r, "/senders", 302)
}
func handleDeleteSender(w http.ResponseWriter, r *http.Request) {
	email := r.URL.Query().Get("email")
	rdb.Del(context.Background(), "sender:"+email)
	db.Exec(context.Background(), "DELETE FROM senders WHERE email=$1", email)
	http.Redirect(w, r, "/senders", 302)
}

// HELPER & UTILS
func seedAdmin() {
	var count int
	db.QueryRow(context.Background(), "SELECT count(*) FROM dashboard_admins").Scan(&count)
	if count == 0 {
		hash, _ := bcrypt.GenerateFromPassword([]byte("SuperAdmin123"), bcrypt.DefaultCost)
		db.Exec(context.Background(), "INSERT INTO dashboard_admins (username, password_hash, role) VALUES ($1, $2, 'superadmin')", "admin", string(hash))
	}
}
func handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" {
		username := r.FormValue("user")
		password := r.FormValue("pass")
		var hash string
		err := db.QueryRow(context.Background(), "SELECT password_hash FROM dashboard_admins WHERE username=$1", username).Scan(&hash)
		if err == nil && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil {
			http.SetCookie(w, &http.Cookie{Name: "session_user", Value: username, Path: "/"})
			http.Redirect(w, r, "/", 302)
			return
		}
		renderLogin(w, "Username atau Password Salah.")
		return
	}
	renderLogin(w, "")
}
func handleLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: "session_user", Value: "", MaxAge: -1})
	http.Redirect(w, r, "/login", 302)
}
func handleAPIStats(w http.ResponseWriter, r *http.Request) {
	sql := `SELECT to_char(sent_at, 'HH24:00'), SUM(CASE WHEN status LIKE 'SUCCESS%' THEN 1 ELSE 0 END), SUM(CASE WHEN status = 'FAILED' THEN 1 ELSE 0 END), AVG(latency_ms) FILTER (WHERE latency_ms > 0) FROM email_logs WHERE sent_at > NOW() - INTERVAL '24 hours' GROUP BY 1 ORDER BY 1;`
	rows, err := db.Query(context.Background(), sql)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	defer rows.Close()
	data := StatsData{}
	for rows.Next() {
		var timeLabel string
		var succ, fail int
		var avgLatency float64
		rows.Scan(&timeLabel, &succ, &fail, &avgLatency)
		data.Labels = append(data.Labels, timeLabel)
		data.Success = append(data.Success, succ)
		data.Failed = append(data.Failed, fail)
		data.AvgLatency = append(data.AvgLatency, avgLatency)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}
func handleAPITopSenders(w http.ResponseWriter, r *http.Request) {
	sql := `SELECT s.app_name, COUNT(l.id) as total_count FROM email_logs l JOIN senders s ON l.sender = s.email WHERE l.sent_at > NOW() - INTERVAL '7 days' GROUP BY s.app_name ORDER BY total_count DESC LIMIT 5;`
	rows, err := db.Query(context.Background(), sql)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	defer rows.Close()
	type TopSender struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	var topSenders []TopSender
	for rows.Next() {
		var ts TopSender
		rows.Scan(&ts.Name, &ts.Count)
		topSenders = append(topSenders, ts)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(topSenders)
}
func authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("session_user")
		if err != nil || c.Value == "" {
			http.Redirect(w, r, "/login", 302)
			return
		}
		next(w, r)
	}
}
func renderLogin(w http.ResponseWriter, errorMsg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	msg := ""
	if errorMsg != "" {
		msg = fmt.Sprintf(`<small style="color:red">%s</small>`, errorMsg)
	}
	w.Write([]byte(fmt.Sprintf(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Login</title><link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/@picocss/pico@1/css/pico.min.css"><style>main{max-width:400px;margin-top:10vh}</style></head><body><main class="container"><article><header><strong>🔒 Login Dashboard</strong></header><form method="POST"><label>Username<input name="user" placeholder="admin" required></label><label>Password<input type="password" name="pass" placeholder="Password" required></label>%s<button type="submit">Login</button></form></article></main></body></html>`, msg)))
}
func render(w http.ResponseWriter, data PageData) { tmpl.Execute(w, data) }
func encrypt(text string) (string, error) {
	block, err := aes.NewCipher(SecretKey)
	if err != nil {
		return "", err
	}
	b := []byte(text)
	ciphertext := make([]byte, aes.BlockSize+len(b))
	iv := ciphertext[:aes.BlockSize]
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		return "", err
	}
	stream := cipher.NewCFBEncrypter(block, iv)
	stream.XORKeyStream(ciphertext[aes.BlockSize:], b)
	return base64.URLEncoding.EncodeToString(ciphertext), nil
}
