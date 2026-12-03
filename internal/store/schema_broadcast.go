package store

// schemaBroadcast is migration 4: Telegram broadcasts (internal/broadcast).
// It only adds tables; nothing that exists is changed.
const schemaBroadcast = `
-- One mass message to one audience.
CREATE TABLE broadcasts (
  id               INTEGER PRIMARY KEY,
  created_at       INTEGER NOT NULL,
  created_by       TEXT    NOT NULL,
  format           TEXT    NOT NULL CHECK (format IN ('plain','markdown')),
  text_src         TEXT    NOT NULL,   -- as the admin typed it
  text_html        TEXT    NOT NULL,   -- what is sent (Telegram HTML)
  audience_kind    TEXT    NOT NULL CHECK (audience_kind IN ('student','group','all','active','left')),
  audience_arg     TEXT    NOT NULL DEFAULT '',
  status           TEXT    NOT NULL CHECK (status IN ('queued','sending','cancelling','cancelled','sent','partial')),
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  confirm_key      TEXT    NOT NULL UNIQUE,  -- a double confirmation finds the first one
  parent_id        INTEGER REFERENCES broadcasts(id) ON DELETE SET NULL,
  root_id          INTEGER NOT NULL,         -- the first broadcast of the chain of repeats (no FK)
  total            INTEGER NOT NULL,
  started_at       INTEGER,
  finished_at      INTEGER,
  stop_reason      TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX broadcasts_created ON broadcasts(created_at);
CREATE INDEX broadcasts_status  ON broadcasts(status);
CREATE INDEX broadcasts_root    ON broadcasts(root_id);

CREATE TABLE broadcast_recipients (
  broadcast_id    INTEGER NOT NULL REFERENCES broadcasts(id) ON DELETE CASCADE,
  student_id      INTEGER NOT NULL REFERENCES students(id),
  chat_id         INTEGER NOT NULL,          -- the Telegram account when the broadcast was queued
  seq             INTEGER NOT NULL,
  status          TEXT    NOT NULL CHECK (status IN ('queued','sending','sent','failed','unknown','cancelled')),
  attempts        INTEGER NOT NULL DEFAULT 0,
  next_attempt_at INTEGER NOT NULL DEFAULT 0,
  reason          TEXT    NOT NULL DEFAULT '',
  updated_at      INTEGER NOT NULL,
  PRIMARY KEY (broadcast_id, student_id)
);
CREATE INDEX broadcast_recipients_queue ON broadcast_recipients(status, next_attempt_at);

-- Technical log of every attempt; rows older than 24 hours are deleted.
-- No names and no message text.
CREATE TABLE broadcast_attempts (
  id           INTEGER PRIMARY KEY,
  at           INTEGER NOT NULL,
  broadcast_id INTEGER NOT NULL,
  student_id   INTEGER NOT NULL,
  attempt      INTEGER NOT NULL,
  outcome      TEXT    NOT NULL,
  code         INTEGER NOT NULL DEFAULT 0,
  detail       TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX broadcast_attempts_at ON broadcast_attempts(at);

-- Who already received a message of a chain of repeats. Written in the same
-- transaction as the 'sent' status; it outlives the deleted original.
CREATE TABLE broadcast_delivered (
  root_id    INTEGER NOT NULL,
  student_id INTEGER NOT NULL,
  PRIMARY KEY (root_id, student_id)
);
`
