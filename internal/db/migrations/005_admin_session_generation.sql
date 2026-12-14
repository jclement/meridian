-- Rotating the single operator generation revokes every outstanding admin cookie.
INSERT INTO settings (name,value) VALUES ('admin_session_generation','1');
