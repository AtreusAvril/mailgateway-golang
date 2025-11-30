package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime/multipart"
	"net/http"
	"net/smtp"
	"net/textproto"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/time/rate"
)

// --- CONFIG ---
const DBConn = "postgres://user:pass@127.0.0.1:5432/maildb"
const RedisAddr = "127.0.0.1:6379"
const SMTPHost = "smtpdm-ap-southeast-1.aliyun.com"
const SMTPPort = "465"
const QueueName = "queue:email_outbound"
const WorkerCount = 16 // V3 LITE: Jumlah Worker untuk 4 Core

var SecretKey = []byte("IniKunciRahasia32BytePanjangnya!") 

// --- STRUCTS & GLOBALS ---
type MailRequest struct { From, To, Subject, Text, HTML string }
type SenderConfig struct { Email, SMTPPass string; AllowedIPs []string; AppName string; RateLimit int }
type LogJob struct { Sender, Recipient, Subject, Status, ErrorMsg string; LatencyMs int; SentAt time.Time }
type CircuitBreaker struct { mu sync.RWMutex; failures int; lastFailure time.Time; isOpen bool; Threshold int; ResetTimeout time.Duration }

var (
	db *pgxpool.Pool; rdb *redis.Client; limiters sync.Map; breaker *CircuitBreaker
)

// Implementasi Circuit Breaker sama seperti sebelumnya
func (cb *CircuitBreaker) RecordFailure() {
	cb.mu.Lock(); defer cb.mu.Unlock(); cb.failures++; cb.lastFailure = time.Now()
	if cb.failures >= cb.Threshold { cb.isOpen = true; log.Println("🔥 CIRCUIT BREAKER OPEN!") }
}
func (cb *CircuitBreaker) RecordSuccess() {
	cb.mu.Lock(); defer cb.mu.Unlock();
	if cb.failures > 0 { cb.failures = 0; cb.isOpen = false; log.Println("✅ Circuit Breaker Closed.") }
}
func (cb *CircuitBreaker) AllowRequest() bool {
	cb.mu.RLock(); defer cb.mu.RUnlock();
	if !cb.isOpen { return true }
	if time.Since(cb.lastFailure) > cb.ResetTimeout { return true }
	return false
}

// --- MAIN ---
func main() {
	if envKey := os.Getenv("APP_SECRET"); len(envKey) == 32 { SecretKey = []byte(envKey) }
	
	var err error
	db, err = pgxpool.New(context.Background(), DBConn); if err != nil { log.Fatalf("❌ DB Error: %v", err) }
	rdb = redis.NewClient(&redis.Options{Addr: RedisAddr}); if _, err := rdb.Ping(context.Background()).Result(); err != nil { log.Fatalf("❌ Redis Error: %v", err) }
	breaker = &CircuitBreaker{Threshold: 10, ResetTimeout: 1 * time.Minute}

	log.Printf("🔥 Starting %d Email Workers...", WorkerCount)
	for i := 0; i < WorkerCount; i++ { go workerProcess(i) }

	http.HandleFunc("/send", handleEnqueue)
	
	log.Println("🚀 GATEWAY V3 (The Blaster) running on :8080")
	if err := http.ListenAndServe(":8080", nil); err != nil { log.Fatal(err) }
}

// --- API HANDLER: Hanya Masukkan ke Antrian ---
func handleEnqueue(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" { http.Error(w, "POST Only", 405); return }

	var req MailRequest
	if json.NewDecoder(r.Body).Decode(&req) != nil { http.Error(w, "Bad JSON", 400); return }

	if _, err := getSenderConfig(req.From); err != nil { http.Error(w, "Sender Unknown", 401); return }

	jsonBytes, _ := json.Marshal(req)
	err := rdb.RPush(context.Background(), QueueName, jsonBytes).Err()
	if err != nil { http.Error(w, "Queue Error", 500); return }

	w.WriteHeader(http.StatusAccepted)
	w.Write([]byte(`{"status":"queued", "message":"Email masuk antrian"}`))
}

// --- WORKER PROCESS: Kuli yang kerja keras di background ---
func workerProcess(id int) {
	ctx := context.Background()
	for {
		res, err := rdb.BLPop(ctx, 0, QueueName).Result()
		if err != nil { continue }

		var req MailRequest
		json.Unmarshal([]byte(res[1]), &req)

		// Cek Circuit Breaker (Jika terbuka, tunda)
		if !breaker.AllowRequest() { rdb.LPush(ctx, QueueName, res[1]); time.Sleep(breaker.ResetTimeout); continue }

		// Dynamic Rate Limiter
		cfg, _ := getSenderConfig(req.From); val, _ := limiters.LoadOrStore(req.From, rate.NewLimiter(rate.Limit(cfg.RateLimit), cfg.RateLimit))
		limiter := val.(*rate.Limiter)
		if limiter.Limit() != rate.Limit(cfg.RateLimit) { limiter.SetLimit(rate.Limit(cfg.RateLimit)); limiter.SetBurst(cfg.RateLimit) }

		limiter.Wait(ctx) // Tunggu sampai boleh lewat

		// KIRIM EMAIL & UKUR LATENSI ⏱️
		start := time.Now()
		sendErr := sendMailMIME(cfg, req)
		latency := int(time.Since(start).Milliseconds())

		// LOGGING HASIL
		status := "SUCCESS"; errMsg := ""
		if sendErr != nil { breaker.RecordFailure(); status = "FAILED"; errMsg = sendErr.Error() } else { breaker.RecordSuccess() }

		db.Exec(ctx, 
			"INSERT INTO email_logs (sender, recipient, subject, status, error_message, sent_at, latency_ms) VALUES ($1, $2, $3, $4, $5, $6, $7)",
			req.From, req.To, req.Subject, status, errMsg, time.Now(), latency)
	}
}

// --- FUNGSI HELPER (getSenderConfig, sendMailMIME, decrypt, getClientIP sama seperti sebelumnya) ---
func getSenderConfig(email string) (SenderConfig, error) {
	ctx := context.Background(); cacheKey := "sender:" + email; var cfg SenderConfig;
	val, err := rdb.Get(ctx, cacheKey).Result();
	if err == nil { json.Unmarshal([]byte(val), &cfg); return cfg, nil }

	err = db.QueryRow(ctx, "SELECT email, smtp_password, allowed_ips, app_name, rate_limit FROM senders WHERE email=$1", email).
		Scan(&cfg.Email, &cfg.SMTPPass, &cfg.AllowedIPs, &cfg.AppName, &cfg.RateLimit)
	if err != nil { return cfg, err }

	if cfg.RateLimit <= 0 { cfg.RateLimit = 1 } 
	decrypted, err := decrypt(cfg.SMTPPass); if err == nil { cfg.SMTPPass = decrypted }

	jsonBytes, _ := json.Marshal(cfg)
	rdb.Set(ctx, cacheKey, jsonBytes, 5*time.Minute)
	return cfg, nil
}

func sendMailMIME(cfg SenderConfig, req MailRequest) error {
	auth := smtp.PlainAuth("", cfg.Email, cfg.SMTPPass, SMTPHost); tlsconfig := &tls.Config{InsecureSkipVerify: false, ServerName: SMTPHost};
	conn, err := tls.Dial("tcp", SMTPHost+":"+SMTPPort, tlsconfig); if err != nil { return err }; defer conn.Close();
	c, err := smtp.NewClient(conn, SMTPHost); if err != nil { return err }; defer c.Quit();

	if err = c.Auth(auth); err != nil { return err };
	if err = c.Mail(cfg.Email); err != nil { return err }; if err = c.Rcpt(req.To); err != nil { return err };

	w, err := c.Data(); if err != nil { return err }; defer w.Close();
	buf := new(bytes.Buffer); writer := multipart.NewWriter(buf);

	headers := fmt.Sprintf("To: %s\r\nFrom: \"%s\" <%s>\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n",
		req.To, cfg.AppName, cfg.Email, req.Subject, writer.Boundary()); w.Write([]byte(headers))

	partText, _ := writer.CreatePart(textproto.MIMEHeader{"Content-Type": {"text/plain; charset=UTF-8"}}); partText.Write([]byte(req.Text))
	htmlContent := req.HTML; if htmlContent == "" { htmlContent = strings.ReplaceAll(req.Text, "\n", "<br>") }
	partHTML, _ := writer.CreatePart(textproto.MIMEHeader{"Content-Type": {"text/html; charset=UTF-8"}}); partHTML.Write([]byte(htmlContent))

	writer.Close(); _, err = w.Write(buf.Bytes());
	return err
}

func decrypt(cryptoText string) (string, error) {
	ciphertext, _ := base64.URLEncoding.DecodeString(cryptoText); block, err := aes.NewCipher(SecretKey); if err != nil { return "", err };
	if len(ciphertext) < aes.BlockSize { return "", errors.New("ciphertext too short") }; iv := ciphertext[:aes.BlockSize]; ciphertext = ciphertext[aes.BlockSize:];
	stream := cipher.NewCFBDecrypter(block, iv); stream.XORKeyStream(ciphertext, ciphertext);
	return string(ciphertext), nil
}
