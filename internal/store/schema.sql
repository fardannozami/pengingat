CREATE TABLE IF NOT EXISTS users (
  id                 bigserial PRIMARY KEY,
  telegram_id        bigint NOT NULL UNIQUE,
  name               text NOT NULL DEFAULT '',
  tz                 text NOT NULL DEFAULT 'Asia/Jakarta',
  ai_provider        text NOT NULL DEFAULT '',
  ai_key             bytea,
  email_token        text NOT NULL UNIQUE,
  google_token       bytea,
  google_calendar_id text NOT NULL DEFAULT '',
  blocked            boolean NOT NULL DEFAULT false,
  created_at         timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS reminders (
  id           bigserial PRIMARY KEY,
  user_id      bigint NOT NULL REFERENCES users ON DELETE CASCADE,
  title        text NOT NULL,
  notes        text NOT NULL DEFAULT '',
  anchor       timestamp NOT NULL, -- waktu lokal di zona tz
  tz           text NOT NULL,
  all_day      boolean NOT NULL,
  freq         text NOT NULL,
  every        int NOT NULL,
  leads        int[] NOT NULL,     -- menit sebelum jatuh tempo
  status       text NOT NULL DEFAULT 'active', -- active | done | deleted
  done_through timestamptz NOT NULL DEFAULT 'epoch',
  next_due     timestamptz,
  next_notify  timestamptz,
  snooze_due   timestamptz,
  snooze_until timestamptz,
  cal_synced   boolean NOT NULL DEFAULT false,
  cal_after    timestamptz NOT NULL DEFAULT now(),
  cal_tries    int NOT NULL DEFAULT 0,
  created_at   timestamptz NOT NULL DEFAULT now(),
  CHECK (isfinite(anchor) AND isfinite(done_through) AND isfinite(next_due) AND isfinite(next_notify) AND isfinite(snooze_due) AND isfinite(snooze_until))
);
CREATE INDEX IF NOT EXISTS reminders_notify ON reminders (next_notify) WHERE status = 'active';
CREATE INDEX IF NOT EXISTS reminders_snooze ON reminders (snooze_until) WHERE snooze_until IS NOT NULL;
CREATE INDEX IF NOT EXISTS reminders_user ON reminders (user_id);

CREATE TABLE IF NOT EXISTS vehicles (
  id            bigserial PRIMARY KEY,
  user_id       bigint NOT NULL REFERENCES users ON DELETE CASCADE,
  name          text NOT NULL,
  last_oil_km   int NOT NULL,
  last_oil_date date NOT NULL,
  interval_km   int NOT NULL,
  current_km    int NOT NULL,
  current_km_at date NOT NULL,
  check_day     int NOT NULL, -- tanggal tanya KM; 31 berarti akhir bulan
  next_check    timestamptz NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS vehicles_name ON vehicles (user_id, lower(name));
CREATE INDEX IF NOT EXISTS vehicles_check ON vehicles (next_check);

-- Pertanyaan KM yang bisa dibalas pengguna.
CREATE TABLE IF NOT EXISTS prompts (
  user_id    bigint NOT NULL REFERENCES users ON DELETE CASCADE,
  message_id bigint NOT NULL,
  vehicle_id bigint NOT NULL REFERENCES vehicles ON DELETE CASCADE,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, message_id)
);

CREATE TABLE IF NOT EXISTS drafts (
  id         bigserial PRIMARY KEY,
  user_id    bigint NOT NULL REFERENCES users ON DELETE CASCADE,
  item       jsonb NOT NULL,
  status     text NOT NULL DEFAULT 'open', -- open | saved | rejected
  origin     text NOT NULL DEFAULT '',     -- subjek email asal
  send_after timestamptz,                  -- NULL bila sudah terkirim ke pengguna
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS emails (
  id         bigserial PRIMARY KEY,
  user_id    bigint NOT NULL REFERENCES users ON DELETE CASCADE,
  message_id text NOT NULL,
  subject    text NOT NULL,
  body       text NOT NULL, -- dikosongkan setelah diproses
  status     text NOT NULL DEFAULT 'queued', -- queued | done | failed
  attempts   int NOT NULL DEFAULT 0,
  run_after  timestamptz NOT NULL DEFAULT now(),
  leased_until timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (user_id, message_id)
);

CREATE TABLE IF NOT EXISTS oauth_states (
  state      text PRIMARY KEY,
  user_id    bigint NOT NULL REFERENCES users ON DELETE CASCADE,
  expires_at timestamptz NOT NULL,
  token      bytea -- terisi bila izin Google sudah diberikan dan menunggu konfirmasi di Telegram
);
