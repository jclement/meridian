-- Keep key IDs available to both stored and pending usage rollups.
ALTER TABLE api_keys ADD COLUMN deleted INTEGER NOT NULL DEFAULT 0;
