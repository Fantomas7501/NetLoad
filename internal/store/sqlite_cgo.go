package store

/*
#cgo LDFLAGS: -lsqlite3
#include <sqlite3.h>
#include <stdlib.h>

static int bind_text_transient(sqlite3_stmt *stmt, int idx, const char *val, int len) {
    return sqlite3_bind_text(stmt, idx, val, len, SQLITE_TRANSIENT);
}
*/
import "C"
import (
	"errors"
	"fmt"
	"sync"
	"unsafe"
)

// sqliteDB wraps a *C.sqlite3 handle with a mutex so concurrent goroutines
// can safely read/write without external database driver dependencies.
type sqliteDB struct {
	mu sync.Mutex
	db *C.sqlite3
}

func openSQLite(path string) (*sqliteDB, error) {
	cPath := C.CString(path)
	defer C.free(unsafe.Pointer(cPath))

	var db *C.sqlite3
	flags := C.SQLITE_OPEN_READWRITE | C.SQLITE_OPEN_CREATE | C.SQLITE_OPEN_FULLMUTEX
	if rc := C.sqlite3_open_v2(cPath, &db, C.int(flags), nil); rc != C.SQLITE_OK {
		errMsg := "sqlite open failed"
		if db != nil {
			errMsg = C.GoString(C.sqlite3_errmsg(db))
			C.sqlite3_close(db)
		}
		return nil, errors.New(errMsg)
	}

	s := &sqliteDB{db: db}
	// Configure WAL mode, reasonable synchronous durability, and busy timeout.
	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA temp_store=MEMORY;",
	}
	for _, p := range pragmas {
		if err := s.execLocked(p); err != nil {
			_ = s.Close()
			return nil, fmt.Errorf("pragma %s: %w", p, err)
		}
	}
	return s, nil
}

func (s *sqliteDB) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	rc := C.sqlite3_close_v2(s.db)
	s.db = nil
	if rc != C.SQLITE_OK {
		return fmt.Errorf("sqlite3_close_v2: code %d", int(rc))
	}
	return nil
}

func (s *sqliteDB) Exec(query string, args ...any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.execLocked(query, args...)
}

func (s *sqliteDB) execLocked(query string, args ...any) error {
	if s.db == nil {
		return errors.New("database is closed")
	}
	if len(args) == 0 {
		cQuery := C.CString(query)
		defer C.free(unsafe.Pointer(cQuery))
		var cErr *C.char
		rc := C.sqlite3_exec(s.db, cQuery, nil, nil, &cErr)
		if rc != C.SQLITE_OK {
			msg := fmt.Sprintf("sqlite error %d", int(rc))
			if cErr != nil {
				msg = C.GoString(cErr)
				C.sqlite3_free(unsafe.Pointer(cErr))
			}
			return errors.New(msg)
		}
		return nil
	}

	stmt, err := s.prepareLocked(query)
	if err != nil {
		return err
	}
	defer C.sqlite3_finalize(stmt)

	if err := bindArgs(stmt, args); err != nil {
		return err
	}
	rc := C.sqlite3_step(stmt)
	if rc != C.SQLITE_DONE && rc != C.SQLITE_ROW {
		return fmt.Errorf("sqlite step: %s", C.GoString(C.sqlite3_errmsg(s.db)))
	}
	return nil
}

type sqliteStmt struct {
	db   *sqliteDB
	stmt *C.sqlite3_stmt
}

func (st *sqliteStmt) Exec(args ...any) error {
	C.sqlite3_reset(st.stmt)
	C.sqlite3_clear_bindings(st.stmt)
	if err := bindArgs(st.stmt, args); err != nil {
		return err
	}
	rc := C.sqlite3_step(st.stmt)
	if rc != C.SQLITE_DONE && rc != C.SQLITE_ROW {
		return fmt.Errorf("sqlite step: %s", C.GoString(C.sqlite3_errmsg(st.db.db)))
	}
	return nil
}

func (st *sqliteStmt) Close() {
	if st.stmt != nil {
		C.sqlite3_finalize(st.stmt)
		st.stmt = nil
	}
}

type sqliteTx struct {
	db *sqliteDB
}

func (tx *sqliteTx) Prepare(query string) (*sqliteStmt, error) {
	stmt, err := tx.db.prepareLocked(query)
	if err != nil {
		return nil, err
	}
	return &sqliteStmt{db: tx.db, stmt: stmt}, nil
}

func (tx *sqliteTx) Exec(query string, args ...any) error {
	return tx.db.execLocked(query, args...)
}

// WithTx executes fn inside an IMMEDIATE SQLite transaction under the DB mutex.
func (s *sqliteDB) WithTx(fn func(tx *sqliteTx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("database is closed")
	}
	if err := s.execLocked("BEGIN IMMEDIATE;"); err != nil {
		return err
	}
	tx := &sqliteTx{db: s}
	if err := fn(tx); err != nil {
		_ = s.execLocked("ROLLBACK;")
		return err
	}
	return s.execLocked("COMMIT;")
}

// sqliteRow provides typed column getters for the current result row.
type sqliteRow struct {
	stmt *C.sqlite3_stmt
}

func (r sqliteRow) Int64(col int) int64 {
	return int64(C.sqlite3_column_int64(r.stmt, C.int(col)))
}

func (r sqliteRow) Uint64(col int) uint64 {
	v := int64(C.sqlite3_column_int64(r.stmt, C.int(col)))
	if v < 0 {
		return 0
	}
	return uint64(v)
}

func (r sqliteRow) Int(col int) int {
	return int(C.sqlite3_column_int64(r.stmt, C.int(col)))
}

func (r sqliteRow) Float64(col int) float64 {
	return float64(C.sqlite3_column_double(r.stmt, C.int(col)))
}

func (r sqliteRow) String(col int) string {
	ptr := C.sqlite3_column_text(r.stmt, C.int(col))
	if ptr == nil {
		return ""
	}
	n := C.sqlite3_column_bytes(r.stmt, C.int(col))
	return C.GoStringN((*C.char)(unsafe.Pointer(ptr)), n)
}

// Query runs a parameterized SELECT and calls scan for every returned row.
func (s *sqliteDB) Query(query string, args []any, scan func(row sqliteRow) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("database is closed")
	}
	stmt, err := s.prepareLocked(query)
	if err != nil {
		return err
	}
	defer C.sqlite3_finalize(stmt)

	if err := bindArgs(stmt, args); err != nil {
		return err
	}

	row := sqliteRow{stmt: stmt}
	for {
		rc := C.sqlite3_step(stmt)
		if rc == C.SQLITE_ROW {
			if err := scan(row); err != nil {
				return err
			}
			continue
		}
		if rc == C.SQLITE_DONE {
			return nil
		}
		return fmt.Errorf("sqlite query step: %s", C.GoString(C.sqlite3_errmsg(s.db)))
	}
}

func (s *sqliteDB) prepareLocked(query string) (*C.sqlite3_stmt, error) {
	cQuery := C.CString(query)
	defer C.free(unsafe.Pointer(cQuery))
	var stmt *C.sqlite3_stmt
	if rc := C.sqlite3_prepare_v2(s.db, cQuery, -1, &stmt, nil); rc != C.SQLITE_OK {
		return nil, fmt.Errorf("sqlite prepare %q: %s", query, C.GoString(C.sqlite3_errmsg(s.db)))
	}
	return stmt, nil
}

func bindArgs(stmt *C.sqlite3_stmt, args []any) error {
	for i, arg := range args {
		idx := C.int(i + 1)
		var rc C.int
		switch v := arg.(type) {
		case nil:
			rc = C.sqlite3_bind_null(stmt, idx)
		case int:
			rc = C.sqlite3_bind_int64(stmt, idx, C.sqlite3_int64(v))
		case int8:
			rc = C.sqlite3_bind_int64(stmt, idx, C.sqlite3_int64(v))
		case int16:
			rc = C.sqlite3_bind_int64(stmt, idx, C.sqlite3_int64(v))
		case int32:
			rc = C.sqlite3_bind_int64(stmt, idx, C.sqlite3_int64(v))
		case int64:
			rc = C.sqlite3_bind_int64(stmt, idx, C.sqlite3_int64(v))
		case uint:
			rc = C.sqlite3_bind_int64(stmt, idx, C.sqlite3_int64(v))
		case uint8:
			rc = C.sqlite3_bind_int64(stmt, idx, C.sqlite3_int64(v))
		case uint16:
			rc = C.sqlite3_bind_int64(stmt, idx, C.sqlite3_int64(v))
		case uint32:
			rc = C.sqlite3_bind_int64(stmt, idx, C.sqlite3_int64(v))
		case uint64:
			rc = C.sqlite3_bind_int64(stmt, idx, C.sqlite3_int64(v))
		case float64:
			rc = C.sqlite3_bind_double(stmt, idx, C.double(v))
		case string:
			cStr := C.CString(v)
			rc = C.bind_text_transient(stmt, idx, cStr, C.int(len(v)))
			C.free(unsafe.Pointer(cStr))
		default:
			return fmt.Errorf("unsupported sqlite arg type %T at index %d", arg, i)
		}
		if rc != C.SQLITE_OK {
			return fmt.Errorf("sqlite bind index %d: code %d", i+1, int(rc))
		}
	}
	return nil
}
