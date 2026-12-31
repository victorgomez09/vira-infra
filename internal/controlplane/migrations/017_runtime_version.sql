ALTER TABLE apps ADD COLUMN runtime_version INTEGER NOT NULL DEFAULT 1
    CHECK (runtime_version BETWEEN 1 AND 4294967295);
UPDATE apps SET runtime_version = config_version;
