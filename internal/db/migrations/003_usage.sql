-- Hourly counters keep nullable public IDs without creating duplicate rows.
CREATE TABLE usage_hourly (
    hour INTEGER NOT NULL,
    key_id INTEGER REFERENCES api_keys(id),
    grp TEXT NOT NULL,
    status_class INTEGER NOT NULL,
    country TEXT NOT NULL,
    requests INTEGER NOT NULL,
    bytes INTEGER NOT NULL
);
CREATE UNIQUE INDEX usage_hourly_bucket ON usage_hourly (hour,ifnull(key_id,0),grp,status_class,country);
CREATE TABLE tile_heat (
    day INTEGER NOT NULL, z8_x INTEGER NOT NULL, z8_y INTEGER NOT NULL, requests INTEGER NOT NULL,
    PRIMARY KEY(day,z8_x,z8_y)
) WITHOUT ROWID;
CREATE TABLE route_heat (
    day INTEGER NOT NULL, z8_x INTEGER NOT NULL, z8_y INTEGER NOT NULL, requests INTEGER NOT NULL,
    PRIMARY KEY(day,z8_x,z8_y)
) WITHOUT ROWID;
CREATE TABLE heat_hourly (
    hour INTEGER NOT NULL, layer TEXT NOT NULL, z8_x INTEGER NOT NULL, z8_y INTEGER NOT NULL, requests INTEGER NOT NULL,
    PRIMARY KEY(hour,layer,z8_x,z8_y)
) WITHOUT ROWID;
CREATE TABLE origin_country_daily (
    day INTEGER NOT NULL, country TEXT NOT NULL, requests INTEGER NOT NULL,
    PRIMARY KEY(day,country)
) WITHOUT ROWID;
INSERT INTO settings (name,value) VALUES ('usage_retention_days','90'), ('heat_retention_days','365');
