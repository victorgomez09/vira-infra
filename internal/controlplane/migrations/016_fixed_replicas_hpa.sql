ALTER TABLE app_scheduling ADD COLUMN hpa_enabled INTEGER NOT NULL DEFAULT 0;
ALTER TABLE app_scheduling ADD COLUMN target_memory_percent INTEGER NOT NULL DEFAULT 0;
ALTER TABLE app_scheduling ADD COLUMN fixed_replicas INTEGER NOT NULL DEFAULT 1;

UPDATE app_scheduling SET fixed_replicas=desired_replicas;

INSERT INTO app_revisions (app_id,version,config)
SELECT app_id,config_version,config FROM apps
WHERE app_id NOT IN (SELECT app_id FROM app_scheduling);

INSERT INTO app_revision_secrets (app_id,version,filename,mount_path,ciphertext)
SELECT a.app_id,a.config_version,s.filename,s.mount_path,s.ciphertext
FROM apps a JOIN app_secrets s ON s.app_id=a.app_id
WHERE a.app_id NOT IN (SELECT app_id FROM app_scheduling);

INSERT INTO app_scheduling
    (app_id,min_replicas,max_replicas,target_cpu_percent,desired_replicas,fixed_replicas,hpa_enabled,target_memory_percent)
SELECT a.app_id,1,100,0,
    (SELECT count(*) FROM placements p WHERE p.managed_app_id=a.app_id) +
        (SELECT count(*) FROM pending_app_replicas p WHERE p.app_id=a.app_id),
    (SELECT count(*) FROM placements p WHERE p.managed_app_id=a.app_id) +
        (SELECT count(*) FROM pending_app_replicas p WHERE p.app_id=a.app_id),0,0
FROM apps a WHERE a.app_id NOT IN (SELECT app_id FROM app_scheduling);

UPDATE placements SET desired_version=(SELECT config_version FROM apps WHERE app_id=placements.managed_app_id)
WHERE managed_app_id IS NOT NULL AND desired_version IS NULL;

DELETE FROM pending_app_replicas;
