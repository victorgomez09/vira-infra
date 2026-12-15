package store

import "database/sql"

type SQLiteStore struct {
	db        *sql.DB
	masterKey []byte
}

func NewSQLiteStore(db *sql.DB, masterKey []byte) *SQLiteStore {
	if db == nil {
		panic("db cannot be nil")
	}
	if masterKey == nil {
		panic("masterKey cannot be nil")
	}
	if len(masterKey) == 0 {
		panic("masterKey cannot be empty")
	}
	if len(masterKey) != 32 {
		panic("masterKey must be 32 bytes")
	}
	db.SetMaxOpenConns(1) // SQLite typically works best with a single connection when using WAL mode
	// Enable WAL mode for better concurrency
	_, err := db.Exec("PRAGMA journal_mode=WAL;")
	if err != nil {
		panic("failed to set WAL mode: " + err.Error())
	}
	// Set foreign key enforcement
	_, err = db.Exec("PRAGMA foreign_keys = ON;")
	if err != nil {
		panic("failed to enable foreign key enforcement: " + err.Error())
	}
	// Set synchronous mode to NORMAL for better performance with WAL
	_, err = db.Exec("PRAGMA synchronous = NORMAL;")
	if err != nil {
		panic("failed to set synchronous mode: " + err.Error())
	}
	// Set busy timeout to avoid "database is locked" errors
	_, err = db.Exec("PRAGMA busy_timeout = 5000;") // 5000 milliseconds = 5 seconds
	if err != nil {
		panic("failed to set busy timeout: " + err.Error())
	}

	return &SQLiteStore{
		db:        db,
		masterKey: masterKey,
	}
}
