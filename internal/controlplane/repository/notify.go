package repository

import "database/sql"

func commitAndNotify(tx *sql.Tx, notify func()) error {
	if err := tx.Commit(); err != nil {
		return err
	}
	notify()
	return nil
}
