-- Run on a public VM after the normal migrations, with psql variables admin_password, guest_password
-- and fernpay_key. Safe to run again: it converges to the same state.
CREATE EXTENSION IF NOT EXISTS pgcrypto;

BEGIN;

-- 1. The seed data's logins and API keys are written in the public repo, so none may work here.
--    ('!' is not a bcrypt hash, so no password matches it.)
UPDATE users SET password_hash = '!' WHERE id = 'usr_dev';
UPDATE api_keys SET revoked_at = now()
  WHERE revoked_at IS NULL
    AND (project_id IN ('proj_dev', 'proj_demo') OR project_id LIKE 'proj\_load\_%');

-- 2. Fernpay, a paying customer: its own org, project, admin (owner) and guest (member).
INSERT INTO orgs (id, name) VALUES ('org_fernpay', 'Fernpay') ON CONFLICT DO NOTHING;
INSERT INTO projects (id, org_id, name) VALUES ('proj_fernpay', 'org_fernpay', 'Fern support agent')
  ON CONFLICT DO NOTHING;

INSERT INTO users (id, email, name, password_hash) VALUES
  ('usr_fern_admin', 'admin@fernpay.example', 'Fernpay Admin', crypt(:'admin_password', gen_salt('bf', 12))),
  ('usr_fern_guest', 'guest@fernpay.example', 'Demo Visitor', crypt(:'guest_password', gen_salt('bf', 12)))
  ON CONFLICT (email) DO UPDATE SET password_hash = EXCLUDED.password_hash;

INSERT INTO memberships (user_id, org_id, role) VALUES
  ('usr_fern_admin', 'org_fernpay', 'owner'),
  ('usr_fern_guest', 'org_fernpay', 'member')
  ON CONFLICT DO NOTHING;

-- 3. Fernpay's ingest key. Only its SHA-256 is stored, as query-svc and ingest expect.
INSERT INTO api_keys (project_id, name, key_prefix, key_hash)
  VALUES ('proj_fernpay', 'fern', left(:'fernpay_key', 10), encode(digest(:'fernpay_key', 'sha256'), 'hex'))
  ON CONFLICT (key_hash) DO UPDATE SET revoked_at = NULL;

COMMIT;
