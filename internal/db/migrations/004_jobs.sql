-- One active job per dataset, one running job across the whole worker.
CREATE TABLE datasets (
    name TEXT PRIMARY KEY,
    schedule TEXT NOT NULL,
    next_run INTEGER NOT NULL DEFAULT 0,
    current_generation TEXT,
    previous_generation TEXT
);
INSERT INTO datasets (name,schedule) VALUES ('elevation','0 3 1 * *'),('basemap','0 3 1 * *'),('routing','0 3 1 * *');
CREATE TABLE generations (
    dataset TEXT NOT NULL REFERENCES datasets(name),
    id TEXT NOT NULL,
    built INTEGER NOT NULL,
    source_timestamp INTEGER NOT NULL,
    duration_seconds INTEGER NOT NULL,
    bytes INTEGER NOT NULL,
    fingerprint TEXT NOT NULL,
    PRIMARY KEY (dataset,id)
);
CREATE TABLE jobs (
    id INTEGER PRIMARY KEY,
    dataset TEXT NOT NULL REFERENCES datasets(name),
    action TEXT NOT NULL CHECK(action IN ('build','rollback')),
    state TEXT NOT NULL CHECK(state IN ('queued','running','succeeded','failed','cancelled')),
    scheduled INTEGER NOT NULL,
    step TEXT NOT NULL DEFAULT '',
    message TEXT NOT NULL DEFAULT '',
    queued INTEGER NOT NULL,
    started INTEGER,
    finished INTEGER,
    cancel_requested INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX one_active_per_dataset ON jobs(dataset) WHERE state IN ('queued','running');
CREATE UNIQUE INDEX one_running_job ON jobs(state) WHERE state='running';
INSERT INTO settings (name,value) VALUES
    ('coverage','["north-america"]'),
    ('route_max_locations','100'),
    ('route_max_distance_m','5000000'),
    ('isochrone_max_contours','4'),
    ('isochrone_max_minutes','120');
