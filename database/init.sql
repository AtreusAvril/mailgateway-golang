-- mail-gateway-project/database/init.sql

-- ==========================================
-- 1. Tabel Utama: SENDER ACCOUNTS (Digunakan oleh Gateway)
-- ==========================================
CREATE TABLE IF NOT EXISTS senders (
    email VARCHAR(255) PRIMARY KEY,
    smtp_password VARCHAR(255) NOT NULL,    -- AES-256 Encrypted
    allowed_ips TEXT[] NOT NULL,
    app_name VARCHAR(100),
    rate_limit INT DEFAULT 10              -- DYNAMIC RATE LIMIT (TPS)
);

-- ==========================================
-- 2. Tabel Logging (DENGAN LATENCY)
-- ==========================================
CREATE TABLE IF NOT EXISTS email_logs (
    id SERIAL PRIMARY KEY,
    sent_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    sender VARCHAR(100),
    recipient VARCHAR(100),
    subject TEXT,
    status VARCHAR(20),
    error_message TEXT,
    latency_ms INT DEFAULT 0               -- Waktu Kirim (ms)
);

-- ==========================================
-- 3. Tabel Admin Dashboard (LOGIN BCrypt)
-- ==========================================
CREATE TABLE IF NOT EXISTS dashboard_admins (
    username VARCHAR(50) PRIMARY KEY,
    password_hash VARCHAR(255) NOT NULL,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);

-- ==========================================
-- 4. Initial Seeder Data (Admin Default)
-- ==========================================
-- Ganti HASH INI dengan hash Bcrypt dari 'SuperAdmin123' milik Anda!
INSERT INTO dashboard_admins (username, password_hash)
VALUES (
    'admin', 
    '$2a$10$i.P3c.d9K5y.0v7O6y6S.pA9yQ1M4mQ2s5z3J4J5H6G7K8L9M0' 
)
ON CONFLICT (username) DO NOTHING;
