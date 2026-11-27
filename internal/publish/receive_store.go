package publish

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"time"
)

const receiveSchema = `
CREATE TABLE receive_tasks (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, description TEXT NOT NULL,
 target TEXT NOT NULL, target_key TEXT NOT NULL, running INTEGER NOT NULL DEFAULT 0,
 version INTEGER NOT NULL DEFAULT 0, token_hash BLOB NOT NULL UNIQUE,
 token_secret BLOB NOT NULL, password BLOB
);
-- Uploads can outlive a deleted task while the target disk is unavailable.
CREATE TABLE receive_uploads (
 id TEXT PRIMARY KEY, receiver TEXT NOT NULL, generation INTEGER NOT NULL, owner BLOB NOT NULL,
 request_id TEXT NOT NULL, name TEXT NOT NULL, size INTEGER NOT NULL, digest TEXT NOT NULL,
 target TEXT NOT NULL, target_key TEXT NOT NULL, stage_key TEXT NOT NULL DEFAULT '',
 data_key TEXT NOT NULL DEFAULT '', offset INTEGER NOT NULL DEFAULT 0,
 phase TEXT NOT NULL DEFAULT 'creating', candidate TEXT NOT NULL DEFAULT '',
 touched INTEGER NOT NULL, cleaned INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
 UNIQUE(receiver, owner, request_id)
);
CREATE INDEX receive_upload_work ON receive_uploads(phase,cleaned,touched);
CREATE TABLE receive_cancellations (
 receiver TEXT NOT NULL REFERENCES receive_tasks ON DELETE CASCADE,
 generation INTEGER NOT NULL, owner BLOB NOT NULL, request_id TEXT NOT NULL, touched INTEGER NOT NULL,
 PRIMARY KEY(receiver,generation,owner,request_id)
);
CREATE INDEX receive_cancel_expiry ON receive_cancellations(touched);
CREATE TABLE receive_receipts (
 upload TEXT PRIMARY KEY REFERENCES receive_uploads,
 receiver TEXT NOT NULL REFERENCES receive_tasks ON DELETE CASCADE,
 name TEXT NOT NULL, target TEXT NOT NULL, target_key TEXT NOT NULL, file_key TEXT NOT NULL,
 size INTEGER NOT NULL, received INTEGER NOT NULL
);
CREATE INDEX receive_receipt_task ON receive_receipts(receiver,received);
ALTER TABLE nodes ADD COLUMN receipt_id TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX received_reference ON nodes(space,receipt_id) WHERE receipt_id!='';
PRAGMA user_version=2;
`

type receiver struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Target      string `json:"target"`
	Running     bool   `json:"running"`
	Protected   bool   `json:"protected"`
	Status      string `json:"status,omitempty"`
	URL         string `json:"url,omitempty"`
	Count       int    `json:"count"`
	key         string
	version     int64
	password    []byte
	token       []byte
}

const receiverColumns = "id,name,description,target,target_key,running,version,password,token_secret"

func scanReceiver(row scanner) (receiver, error) {
	var item receiver
	err := row.Scan(&item.ID, &item.Name, &item.Description, &item.Target, &item.key, &item.Running, &item.version, &item.password, &item.token)
	item.Protected = len(item.password) != 0
	return item, err
}

func (s *store) receiver(ctx context.Context, id string) (receiver, error) {
	return scanReceiver(s.db.QueryRowContext(ctx, "SELECT "+receiverColumns+" FROM receive_tasks WHERE id=?", id))
}

func (s *store) receiverByToken(ctx context.Context, token string) (receiver, error) {
	hash := sha256.Sum256([]byte(token))
	return scanReceiver(s.db.QueryRowContext(ctx, "SELECT "+receiverColumns+" FROM receive_tasks WHERE token_hash=?", hash[:]))
}

type upload struct {
	ID         string
	receiver   string
	generation int64
	owner      []byte
	requestID  string
	name       string
	size       int64
	digest     string
	target     string
	targetKey  string
	stageKey   string
	dataKey    string
	offset     int64
	phase      string
	candidate  string
	touched    int64
	lastError  string
}

const uploadColumns = "id,receiver,generation,owner,request_id,name,size,digest,target,target_key,stage_key,data_key,offset,phase,candidate,touched,last_error"

func scanUpload(row scanner) (upload, error) {
	var u upload
	err := row.Scan(&u.ID, &u.receiver, &u.generation, &u.owner, &u.requestID, &u.name, &u.size, &u.digest, &u.target, &u.targetKey, &u.stageKey, &u.dataKey, &u.offset, &u.phase, &u.candidate, &u.touched, &u.lastError)
	return u, err
}

func (s *store) upload(ctx context.Context, id string) (upload, error) {
	return scanUpload(s.db.QueryRowContext(ctx, "SELECT "+uploadColumns+" FROM receive_uploads WHERE id=?", id))
}

func (s *store) uploads(ctx context.Context, where string, args ...any) ([]upload, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+uploadColumns+" FROM receive_uploads "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []upload{}
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, u)
	}
	return list, rows.Err()
}

type receipt struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Target      string `json:"target"`
	Size        int64  `json:"size"`
	Received    int64  `json:"received"`
	Format      string `json:"format,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
	targetKey   string
	fileKey     string
}

const receiptColumns = "upload,name,target,size,received,target_key,file_key"

func scanReceipt(row scanner) (receipt, error) {
	var item receipt
	err := row.Scan(&item.ID, &item.Name, &item.Target, &item.Size, &item.Received, &item.targetKey, &item.fileKey)
	item.Format = previewFormat(item.Name)
	return item, err
}

func (s *store) receipt(ctx context.Context, receiverID, uploadID string) (receipt, error) {
	return scanReceipt(s.db.QueryRowContext(ctx, "SELECT "+receiptColumns+" FROM receive_receipts WHERE receiver=? AND upload=?", receiverID, uploadID))
}

func (s *store) finishReceipt(ctx context.Context, u upload, name string) error {
	return s.change(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO receive_receipts(upload,receiver,name,target,target_key,file_key,size,received)
			SELECT ?,id,?,?,?,?,?,? FROM receive_tasks WHERE id=? ON CONFLICT(upload) DO NOTHING`,
			u.ID, name, u.target, u.targetKey, u.dataKey, u.size, time.Now().UnixMilli(), u.receiver); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE receive_uploads SET phase='done',candidate=?,offset=size,last_error='' WHERE id=?", name, u.ID)
		return err
	})
}
