package publish

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const (
	visible = 1 << iota
	preview
	download
	allPermissions = visible | preview | download
)

var (
	errInvalid         = errors.New("请检查填写的内容和所选位置。")
	errConflict        = errors.New("当前目录下已有同名项目。")
	errEmpty           = errors.New("至少添加一个文件引用或目录映射才能开始发布。")
	errMissing         = sql.ErrNoRows
	errTokenProtection = errors.New("无法访问本机钥匙串，请解锁钥匙串后重试。")
)

type space struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Description         string `json:"description"`
	Running             bool   `json:"running"`
	Protected           bool   `json:"protected"`
	ShareURL            string `json:"shareUrl,omitempty"`
	Status              string `json:"status,omitempty"`
	version             int64
	password, encrypted []byte
}

type node struct {
	ID                       string `json:"id"`
	Parent                   string `json:"parent"`
	Name                     string `json:"name"`
	Kind                     string `json:"kind"`
	Source                   string `json:"source,omitempty"`
	Unavailable              bool   `json:"unavailable,omitempty"`
	Permissions              int    `json:"permissions"`
	Size                     int64  `json:"size"`
	Modified                 int64  `json:"modified,omitempty"`
	Format                   string `json:"format,omitempty"`
	ChildCount               *int   `json:"childCount,omitempty"`
	Dropped                  bool   `json:"dropped,omitempty"`
	ReceiptID                string `json:"-"`
	Space, Anchor, RootKey   string `json:"-"`
	mount, relative, fileKey string
	pathKey                  string
}

type store struct {
	db     *sql.DB
	tokens TokenProtection
}

const schema = `
CREATE TABLE spaces (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
 running INTEGER NOT NULL DEFAULT 0, version INTEGER NOT NULL DEFAULT 0,
 token_hash BLOB NOT NULL UNIQUE, token_secret BLOB NOT NULL, password BLOB
);
CREATE TABLE nodes (
 id TEXT PRIMARY KEY, space TEXT NOT NULL REFERENCES spaces ON DELETE CASCADE,
 parent TEXT REFERENCES nodes ON DELETE CASCADE, name TEXT NOT NULL, name_key TEXT NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('folder','file','mount')), anchor TEXT NOT NULL DEFAULT '',
 source TEXT NOT NULL DEFAULT '', root_key TEXT NOT NULL DEFAULT '', permissions INTEGER NOT NULL DEFAULT 7
);
CREATE UNIQUE INDEX node_names ON nodes(space, COALESCE(parent,''), name_key);
CREATE INDEX node_parent ON nodes(parent);
CREATE TABLE mapped_permissions (
 mount TEXT NOT NULL REFERENCES nodes ON DELETE CASCADE,
 kind TEXT NOT NULL CHECK(kind IN ('identity','path')), key TEXT NOT NULL,
 permissions INTEGER NOT NULL, PRIMARY KEY (mount,kind,key)
);
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
PRAGMA user_version = 1;
`

const receiptFileIdentitySchema = `
ALTER TABLE nodes ADD COLUMN file_key TEXT NOT NULL DEFAULT '';
UPDATE nodes SET file_key=COALESCE(
 (SELECT file_key FROM receive_receipts WHERE upload=nodes.receipt_id),
 (SELECT data_key FROM receive_uploads WHERE id=nodes.receipt_id), ''
) WHERE receipt_id!='';
PRAGMA user_version=3;
`

func databaseURL(dir, query string) string {
	path := filepath.ToSlash(filepath.Join(dir, "shareport.sqlite3"))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path, RawQuery: query}).String()
}

// BackupDatabase takes a consistent SQLite snapshot of an existing profile,
// including committed changes still in the WAL. The caller owns the profile lock.
func BackupDatabase(ctx context.Context, dir string) error {
	if _, err := os.Stat(filepath.Join(dir, "shareport.sqlite3")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	db, err := sql.Open("sqlite", databaseURL(dir, "mode=ro&_pragma=busy_timeout(5000)"))
	if err != nil {
		return err
	}
	defer db.Close()
	staging, err := os.MkdirTemp(dir, ".upgrade-")
	if err != nil {
		return err
	}
	defer os.Remove(staging)
	backup := filepath.Join(staging, "shareport.sqlite3")
	defer os.Remove(backup)
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", backup); err != nil {
		return err
	}
	return os.Rename(backup, filepath.Join(dir, "shareport-before-upgrade.sqlite3"))
}

func openStore(dir string, tokens TokenProtection) (*store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", databaseURL(dir, "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	tx, err := db.Begin()
	if err != nil {
		db.Close()
		return nil, err
	}
	var version int
	err = tx.QueryRow("PRAGMA user_version").Scan(&version)
	if err == nil {
		if version > 3 || version < 0 {
			err = fmt.Errorf("数据库版本 %d 高于当前程序支持的版本", version)
		}
		if err == nil && version == 0 {
			_, err = tx.Exec(schema)
		}
		if err == nil && version < 2 {
			_, err = tx.Exec(receiveSchema)
		}
		if err == nil && version < 3 {
			_, err = tx.Exec(receiptFileIdentitySchema)
		}
	}
	if err != nil {
		tx.Rollback()
		db.Close()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		db.Close()
		return nil, err
	}
	return &store{db: db, tokens: tokens}, nil
}

func (s *store) change(ctx context.Context, action func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := action(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type scanner interface{ Scan(...any) error }

const spaceColumns = "id,name,description,running,version,password,token_secret"

func readSpace(row scanner) (space, error) {
	var p space
	err := row.Scan(&p.ID, &p.Name, &p.Description, &p.Running, &p.version, &p.password, &p.encrypted)
	p.Protected = len(p.password) != 0
	return p, err
}

func (s *store) spaces(ctx context.Context) ([]space, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+spaceColumns+" FROM spaces ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []space{}
	for rows.Next() {
		p, err := readSpace(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

func (s *store) byToken(ctx context.Context, token string) (space, error) {
	hash := sha256.Sum256([]byte(token))
	return readSpace(s.db.QueryRowContext(ctx, "SELECT "+spaceColumns+" FROM spaces WHERE token_hash=?", hash[:]))
}

func (s *store) getSpace(ctx context.Context, id string) (space, error) {
	return readSpace(s.db.QueryRowContext(ctx, "SELECT "+spaceColumns+" FROM spaces WHERE id=?", id))
}

func (s *store) createSpace(ctx context.Context, name, description string) (space, error) {
	id := rand.Text()
	hash, encrypted, err := s.newToken()
	if err != nil {
		return space{}, err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO spaces(id,name,description,token_hash,token_secret) VALUES (?,?,?,?,?)", id, name, description, hash, encrypted)
	if err != nil {
		return space{}, err
	}
	return s.getSpace(ctx, id)
}

func (s *store) newToken() ([]byte, []byte, error) {
	token := []byte(rand.Text())
	hash := sha256.Sum256(token)
	encrypted, err := s.tokens.protect(token)
	return hash[:], encrypted, err
}

func (s *store) setRunning(ctx context.Context, id string, running bool) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		if running {
			var count int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM nodes WHERE space=? AND kind!='folder'", id).Scan(&count); err != nil {
				return err
			}
			if count == 0 {
				return errEmpty
			}
		}
		_, err := tx.ExecContext(ctx, "UPDATE spaces SET running=?,version=version+CASE WHEN running!=? THEN 1 ELSE 0 END WHERE id=?", running, running, id)
		return err
	})
}

const nodeColumns = "id,space,COALESCE(parent,''),name,kind,anchor,source,root_key,permissions,receipt_id,file_key"

func readNode(row scanner) (node, error) {
	var n node
	err := row.Scan(&n.ID, &n.Space, &n.Parent, &n.Name, &n.Kind, &n.Anchor, &n.Source, &n.RootKey, &n.Permissions, &n.ReceiptID, &n.fileKey)
	return n, err
}

func (s *store) queryNodes(ctx context.Context, where string, args ...any) ([]node, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+nodeColumns+" FROM nodes "+where+" ORDER BY name_key,id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []node{}
	for rows.Next() {
		n, err := readNode(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, n)
	}
	return list, rows.Err()
}

func (s *store) getNode(ctx context.Context, sid, id string) (node, error) {
	return readNode(s.db.QueryRowContext(ctx, "SELECT "+nodeColumns+" FROM nodes WHERE space=? AND id=?", sid, id))
}

func assignParent(ctx context.Context, tx *sql.Tx, sid, id, parent string) error {
	for ancestor := parent; ancestor != ""; {
		if ancestor == id {
			return errInvalid
		}
		var kind string
		err := tx.QueryRowContext(ctx, "SELECT kind,COALESCE(parent,'') FROM nodes WHERE space=? AND id=?", sid, ancestor).Scan(&kind, &ancestor)
		if err != nil || kind != "folder" {
			return errInvalid
		}
	}
	return nil
}

func availableName(ctx context.Context, tx *sql.Tx, n node) error {
	var exists bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM nodes WHERE space=? AND COALESCE(parent,'')=? AND name_key=? AND id!=?)", n.Space, n.Parent, strings.ToLower(n.Name), n.ID).Scan(&exists)
	if err != nil {
		return err
	}
	if exists {
		return errConflict
	}
	return nil
}

func (s *store) saveNode(ctx context.Context, n node, create bool) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		if err := assignParent(ctx, tx, n.Space, n.ID, n.Parent); err != nil {
			return err
		}
		if err := availableName(ctx, tx, n); err != nil {
			return err
		}
		if create {
			_, err := tx.ExecContext(ctx, "INSERT INTO nodes (id,space,parent,name,name_key,kind,anchor,source,root_key,permissions,receipt_id,file_key) VALUES (?,?,NULLIF(?,''),?,?,?,?,?,?,?,?,?)",
				n.ID, n.Space, n.Parent, n.Name, strings.ToLower(n.Name), n.Kind, n.Anchor, n.Source, n.RootKey, n.Permissions, n.ReceiptID, n.fileKey)
			return err
		}
		result, err := tx.ExecContext(ctx, "UPDATE nodes SET parent=NULLIF(?,''),name=?,name_key=?,anchor=?,source=?,root_key=?,permissions=?,receipt_id=?,file_key=? WHERE id=? AND space=?",
			n.Parent, n.Name, strings.ToLower(n.Name), n.Anchor, n.Source, n.RootKey, n.Permissions, n.ReceiptID, n.fileKey, n.ID, n.Space)
		return requireChange(result, err)
	})
}

func requireChange(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return errMissing
	}
	return err
}

func (s *store) removeNode(ctx context.Context, sid, id string) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		if err := requireChange(tx.ExecContext(ctx, "DELETE FROM nodes WHERE space=? AND id=?", sid, id)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE spaces SET running=0,version=version+1 WHERE id=? AND running=1 AND NOT EXISTS (SELECT 1 FROM nodes WHERE space=? AND kind!='folder')", sid, sid)
		return err
	})
}

type rules struct{ identity, paths map[string]int }

func (r rules) apply(n node) int {
	permissions := allPermissions
	if p, ok := r.identity[n.fileKey]; ok {
		permissions &= p
	}
	if p, ok := r.paths[n.pathKey]; ok {
		permissions &= p
	}
	return permissions
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *store) mappingRules(ctx context.Context, mount string) (rules, error) {
	return readRules(ctx, s.db, mount)
}

func readRules(ctx context.Context, db queryer, mount string) (rules, error) {
	r := rules{identity: map[string]int{}, paths: map[string]int{}}
	rows, err := db.QueryContext(ctx, "SELECT kind,key,permissions FROM mapped_permissions WHERE mount=?", mount)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, key string
		var permission int
		if err := rows.Scan(&kind, &key, &permission); err != nil {
			return r, err
		}
		if kind == "identity" {
			r.identity[key] = permission
		} else {
			r.paths[key] = permission
		}
	}
	return r, rows.Err()
}

func (s *store) setRule(ctx context.Context, n node, permission int) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO mapped_permissions(mount,kind,key,permissions) VALUES (?,'identity',?,?),(?,'path',?,?) ON CONFLICT(mount,kind,key) DO UPDATE SET permissions=excluded.permissions",
			n.mount, n.fileKey, permission, n.mount, n.pathKey, permission)
		return err
	})
}

func (s *store) carryRules(ctx context.Context, mount node, entries map[string]node) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		var current bool
		err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM nodes WHERE id=? AND anchor=? AND root_key=?)", mount.ID, mount.Anchor, mount.RootKey).Scan(&current)
		if err != nil {
			return err
		}
		if !current {
			return errMissing
		}
		policies, err := readRules(ctx, tx, mount.ID)
		if err != nil || len(policies.identity)+len(policies.paths) == 0 {
			return err
		}
		// Carry path restrictions onto replacement identities before writing the
		// resulting identity restrictions to their currently observed paths.
		byIdentity := map[string]int{}
		for _, n := range entries {
			if n.Kind != "file" {
				continue
			}
			permission := policies.apply(n)
			if previous, ok := byIdentity[n.fileKey]; ok {
				permission &= previous
			}
			if permission != allPermissions {
				byIdentity[n.fileKey] = permission
			}
		}
		for key, permission := range byIdentity {
			if current, ok := policies.identity[key]; !ok || permission != current {
				if err := carryRule(ctx, tx, mount.ID, "identity", key, permission); err != nil {
					return err
				}
			}
		}
		for _, n := range entries {
			if permission, ok := byIdentity[n.fileKey]; ok && n.Kind == "file" {
				key := n.pathKey
				if current, ok := policies.paths[key]; !ok || permission != current {
					if err := carryRule(ctx, tx, mount.ID, "path", key, permission); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
}

func carryRule(ctx context.Context, tx *sql.Tx, mount, kind, key string, permission int) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO mapped_permissions(mount,kind,key,permissions) VALUES (?,?,?,?) ON CONFLICT(mount,kind,key) DO UPDATE SET permissions=permissions & excluded.permissions",
		mount, kind, key, permission)
	return err
}
