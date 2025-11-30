🚀 Mail Gateway V4 (High Performance & RBAC)

Mail Gateway V4 adalah sistem pengiriman email berkinerja tinggi yang dirancang dengan arsitektur Asynchronous Queueing. Sistem ini mampu menangani ribuan request per detik tanpa membuat aplikasi klien menunggu (non-blocking), serta dilengkapi dengan Dashboard Monitoring lengkap dengan sistem Role-Based Access Control (RBAC).

🧠 Konsep & Arsitektur (Kenapa ini Cepat?)

Aplikasi ini tidak mengirim email secara langsung saat ada request. Sistem bekerja seperti restoran cepat saji:

Gateway (Kasir): Menerima request email via API (/send). Tugasnya hanya validasi dan memasukkan data ke Redis (Antrian). Respon ke klien instan (ms).

Redis (Dapur): Menyimpan ribuan antrian email yang siap diproses.

Worker Pool (Koki): Program background (Golang Goroutines) yang mengambil antrian dari Redis dan mengirimnya ke SMTP Server (Aliyun/Gmail/dll) secara paralel.

Database: Mencatat log sukses/gagal dan konfigurasi sender.

Fitur Utama

⚡ Ultra Fast API: Response time < 10ms (karena hanya push ke Redis).

🛡️ Rate Limiter: Membatasi kecepatan kirim per sender (TPS) agar tidak kena blokir SMTP.

🔌 Circuit Breaker: Otomatis "istirahat" jika SMTP Server down, mencegah sistem macet.

👥 RBAC Dashboard: 3 Level akses (Superadmin, Operator, User).

📊 Live Monitoring: Grafik traffic dan latensi real-time.

🛠️ Persyaratan Sistem (Prerequisites)

Sebelum mulai, pastikan di laptop/server sudah terinstall:

Golang (v1.21+)

Podman (atau Docker)

Git

🚀 Cara Install & Menjalankan (Step-by-Step)

1. Clone Repository

git clone [https://github.com/AtreusAvril/mailgateway-golang.git](https://github.com/AtreusAvril/mailgateway-golang.git)
cd mailgateway-golang


2. Siapkan Infrastruktur (Database & Redis)

Kita menggunakan Podman untuk menjalankan database agar lingkungan bersih.

# 1. Buat Pod (Wadah untuk semua container)
podman pod create --name mailstack -p 8080:8080 -p 8081:8081

# 2. Jalankan PostgreSQL (Database)
podman run -d --name db-local --pod mailstack \
  --memory 512m \
  -e POSTGRES_USER=user -e POSTGRES_PASSWORD=pass -e POSTGRES_DB=maildb \
  docker.io/postgres:alpine \
  -c 'shared_buffers=128MB' -c 'max_connections=50'

# 3. Jalankan Redis (Queue & Cache)
podman run -d --name redis-local --pod mailstack \
  --memory 256m \
  docker.io/redis:alpine redis-server --maxmemory 64mb --maxmemory-policy allkeys-lru


3. Inisialisasi Database

Kamu perlu membuat tabel-tabelnya dulu. Copy script SQL di bawah ini dan jalankan di dalam container database.

Masuk ke database:

podman exec -it db-local psql -U user -d maildb


Paste SQL berikut di terminal PostgreSQL:

-- Tabel Akun Pengirim
CREATE TABLE IF NOT EXISTS senders (
    email VARCHAR(255) PRIMARY KEY,
    smtp_password VARCHAR(255) NOT NULL,
    allowed_ips TEXT[] NOT NULL,
    app_name VARCHAR(100),
    rate_limit INT DEFAULT 10
);

-- Tabel Log Email
CREATE TABLE IF NOT EXISTS email_logs (
    id SERIAL PRIMARY KEY,
    sent_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    sender VARCHAR(100),
    recipient VARCHAR(100),
    subject TEXT,
    status VARCHAR(20),
    error_message TEXT,
    latency_ms INT DEFAULT 0
);

-- Tabel Admin Dashboard
CREATE TABLE IF NOT EXISTS dashboard_admins (
    username VARCHAR(50) PRIMARY KEY,
    password_hash VARCHAR(255) NOT NULL,
    role VARCHAR(20) DEFAULT 'user',
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

-- Keluar dari postgres
\q


4. Build & Run Gateway (Backend)

Buka terminal baru di folder project.

cd services/gateway
podman build -t mail-gateway-v4 .
cd ../..

# Jalankan Gateway
podman run -d --name app-local --pod mailstack --memory 256m mail-gateway-v4


5. Build & Run Dashboard (Frontend UI)

cd services/dashboard
podman build -t mail-dashboard-v4 .
cd ../..

# Jalankan Dashboard
podman run -d --name dashboard-local --pod mailstack --memory 128m mail-dashboard-v4


🎮 Cara Menggunakan

1. Akses Dashboard

Buka browser dan akses: http://localhost:8081

Default Login:

Username: admin

Password: SuperAdmin123

Role: Superadmin

2. Setup Pengirim (Wajib!)

Agar bisa kirim email, kamu harus daftarkan akun SMTP (misal dari Aliyun/Gmail) di menu Senders.

Login ke Dashboard.

Masuk menu Senders.

Klik Add New Sender.

Masukkan Email, Password SMTP, dan Rate Limit (misal 100 TPS).

3. Tes Kirim Email (API)

Gunakan curl atau Postman untuk mengirim email ke port 8080.

curl -X POST http://localhost:8080/send \
-H "Content-Type: application/json" \
-d '{
    "from": "email_terdaftar_di_dashboard@domain.com",
    "to": "tujuan@gmail.com",
    "subject": "Test Gateway V4",
    "text": "Halo, ini pesan text",
    "html": "<h1>Halo</h1><p>Ini pesan HTML</p>"
}'


Jika sukses, kamu akan dapat respon JSON queued.

🔐 Penjelasan Role (RBAC)

Sistem ini memiliki 3 tingkatan akses untuk keamanan:

Role

Deskripsi

Akses Menu

Superadmin

Administrator Utama (Dewa)

✅ Monitoring & Logs



✅ Manage Senders (Add/Edit/Del)



✅ Manage Admins (Tambah User Baru)

Operator

Tim Teknis / Operasional

✅ Monitoring & Logs



✅ Manage Senders (Add/Edit/Del)



❌ Manage Admins

User

Viewer / Management

✅ Monitoring & Logs (Read Only)



❌ Manage Senders (Cuma bisa lihat)



❌ Manage Admins

❓ Troubleshooting

Cek apakah container hidup:

podman ps --pod


Cek Log jika ada error:

# Log Gateway (Proses kirim)
podman logs --tail 50 app-local

# Log Dashboard (Login/Web)
podman logs --tail 50 dashboard-local


Reset Total (Hapus semua & Ulangi):

podman pod rm -f mailstack
