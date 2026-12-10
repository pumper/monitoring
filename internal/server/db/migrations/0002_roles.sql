-- Read-only grants for Grafana and the read API. Roles are created by the
-- deployment's init script (with passwords from secret files); grants are
-- applied only when the roles exist, so a bare database still migrates.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'grafana_ro') THEN
    EXECUTE 'GRANT USAGE ON SCHEMA public TO grafana_ro';
    EXECUTE 'GRANT SELECT ON ALL TABLES IN SCHEMA public TO grafana_ro';
    EXECUTE 'ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO grafana_ro';
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'mon_api') THEN
    EXECUTE 'GRANT USAGE ON SCHEMA public TO mon_api';
    EXECUTE 'GRANT SELECT ON ALL TABLES IN SCHEMA public TO mon_api';
    EXECUTE 'ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO mon_api';
    EXECUTE 'GRANT INSERT, UPDATE ON test_runs, alert_annotations TO mon_api';
    EXECUTE 'GRANT USAGE ON ALL SEQUENCES IN SCHEMA public TO mon_api';
  END IF;
END
$$;
