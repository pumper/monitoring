-- Finalization scans legs by arrival time.
CREATE INDEX idx_legs_updated ON legs (updated_at);
