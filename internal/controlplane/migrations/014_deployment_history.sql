ALTER TABLE builds ADD COLUMN build_requested INTEGER NOT NULL DEFAULT 1;
ALTER TABLE nodes ADD COLUMN image_pull INTEGER NOT NULL DEFAULT 0;
ALTER TABLE builds ADD COLUMN published_at INTEGER;
UPDATE builds SET published_at=created_at WHERE build_requested=1 AND artifact IS NOT NULL AND artifact<>''
    AND (status IN ('published','succeeded') OR (status='failed' AND error LIKE 'could not apply application:%'));
