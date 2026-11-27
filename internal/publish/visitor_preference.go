package publish

import (
	"context"
	"errors"
)

func (p *Service) PreferredVisitorIP(ctx context.Context) (string, error) {
	var ip string
	err := p.store.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='visitor_ipv4'").Scan(&ip)
	if errors.Is(err, errMissing) {
		return "", nil
	}
	return ip, err
}

func (p *Service) SetPreferredVisitorIP(ctx context.Context, ip string) error {
	_, err := p.store.db.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES('visitor_ipv4',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", ip)
	return err
}
