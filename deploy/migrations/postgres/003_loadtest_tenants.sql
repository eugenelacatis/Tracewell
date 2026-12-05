-- Tracewell Postgres schema, round 3 additions. Runs after postgres_round2.sql and is safe to run twice.
-- Contract owned by all tracks. Track B copies this into deploy/migrations/postgres/003_loadtest_tenants.sql
-- unchanged, so existing volumes pick it up without a reset.
-- Readers: ingest-svc and query-svc (api_keys). Users: loadtest/k6.js, deploy/scripts/chaos-demo.sh.

-- Load-test tenants. traces.raw is keyed by project_id, so one project only ever lands on one of the
-- 6 partitions. These 12 IDs (61..72, not 01..12) were picked so the Kafka murmur2 partitioner, which
-- franz-go uses by default, puts exactly 2 projects on each partition:
--   0: proj_load_67, proj_load_69
--   1: proj_load_62, proj_load_65
--   2: proj_load_66, proj_load_70
--   3: proj_load_68, proj_load_71
--   4: proj_load_61, proj_load_72
--   5: proj_load_63, proj_load_64
-- No dashboard user belongs to org_load. API key for proj_load_NN: tw_load_NN (e.g. tw_load_61).
INSERT INTO orgs (id, name) VALUES ('org_load', 'Load Test Org') ON CONFLICT DO NOTHING;
INSERT INTO projects (id, org_id, name) VALUES ('proj_load_61', 'org_load', 'Load 61') ON CONFLICT DO NOTHING;
INSERT INTO projects (id, org_id, name) VALUES ('proj_load_62', 'org_load', 'Load 62') ON CONFLICT DO NOTHING;
INSERT INTO projects (id, org_id, name) VALUES ('proj_load_63', 'org_load', 'Load 63') ON CONFLICT DO NOTHING;
INSERT INTO projects (id, org_id, name) VALUES ('proj_load_64', 'org_load', 'Load 64') ON CONFLICT DO NOTHING;
INSERT INTO projects (id, org_id, name) VALUES ('proj_load_65', 'org_load', 'Load 65') ON CONFLICT DO NOTHING;
INSERT INTO projects (id, org_id, name) VALUES ('proj_load_66', 'org_load', 'Load 66') ON CONFLICT DO NOTHING;
INSERT INTO projects (id, org_id, name) VALUES ('proj_load_67', 'org_load', 'Load 67') ON CONFLICT DO NOTHING;
INSERT INTO projects (id, org_id, name) VALUES ('proj_load_68', 'org_load', 'Load 68') ON CONFLICT DO NOTHING;
INSERT INTO projects (id, org_id, name) VALUES ('proj_load_69', 'org_load', 'Load 69') ON CONFLICT DO NOTHING;
INSERT INTO projects (id, org_id, name) VALUES ('proj_load_70', 'org_load', 'Load 70') ON CONFLICT DO NOTHING;
INSERT INTO projects (id, org_id, name) VALUES ('proj_load_71', 'org_load', 'Load 71') ON CONFLICT DO NOTHING;
INSERT INTO projects (id, org_id, name) VALUES ('proj_load_72', 'org_load', 'Load 72') ON CONFLICT DO NOTHING;
INSERT INTO api_keys (project_id, name, key_prefix, key_hash) VALUES
    ('proj_load_61', 'load test', 'tw_load_61', '35f6c653fb3e2a64f3ceb67b83d54382aadd8b27400deb2de4323f1674432445'),
    ('proj_load_62', 'load test', 'tw_load_62', 'd6344451f9edc69f8bae08db8a024cf97a7b3afa1c0314f9b72014f34097a249'),
    ('proj_load_63', 'load test', 'tw_load_63', '9118c7508228315dd3a1dbf6f6293e2fe058e5b5df008062823ed8884817d8fc'),
    ('proj_load_64', 'load test', 'tw_load_64', '88e94480406a96f9acb33803be74edbe1a2933f1b6ff9e1b8672907ac141e48a'),
    ('proj_load_65', 'load test', 'tw_load_65', '33c4e3cc8624bf4122fb4445f3fc9ef8a9970d7753defa3542caecffd886ed85'),
    ('proj_load_66', 'load test', 'tw_load_66', 'afb460dac07dfe019a267f57fb4967490507f0667ccc256b557a751e4eef809d'),
    ('proj_load_67', 'load test', 'tw_load_67', '5f8431e764f0343bb27c0147bb0221e4b279efe43c6a64e1258919c89c897df7'),
    ('proj_load_68', 'load test', 'tw_load_68', 'cbde9d39de4d9f5d6d8b6bd9ea59d5dcbe17531281d65c14d43f7ce1c63981fc'),
    ('proj_load_69', 'load test', 'tw_load_69', '48a9f2f15cd2501b142e2b900dfdb8fd4385649268bfa03f46062426f1a15d9b'),
    ('proj_load_70', 'load test', 'tw_load_70', '8711555aeea8c4f08e9a10527a9a482c4c17eea1056f999c89a5af93eb0d4cff'),
    ('proj_load_71', 'load test', 'tw_load_71', '09ebbac50ba55417d7161a5dae9ddf6d5d0c076aa75e7406d0d322e5e8688450'),
    ('proj_load_72', 'load test', 'tw_load_72', 'c4fa78038b75570c014370a052c5aec8dc1095c51a63d7bdbd07b2e66f343a8a')
ON CONFLICT DO NOTHING;
