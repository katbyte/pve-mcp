package tools

import (
	"cmp"
	"context"
	"fmt"
	"time"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/pve-mcp/sdk/pve"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// defaultExpiryDays is how near its end a user or token audit_access reports, unless told another.
const defaultExpiryDays = 30

// accessAudit looks at who may sign in: a user or token that has stopped working or soon will, and a user whose second factor is locked. A user
// switched off is left alone, as that is meant.
type accessAudit struct {
	now  time.Time
	days int
}

func (a accessAudit) run(ctx context.Context, r *registry) (*findings, error) {
	res, err := r.pve.GetAccessUsers(ctx, pve.GetAccessUsersOptions{Full: new(true)})
	if err != nil {
		return nil, fmt.Errorf("listing the users: %w", err)
	}
	days := cmp.Or(a.days, defaultExpiryDays)
	soonSeconds := a.now.Add(time.Duration(days) * 24 * time.Hour).Unix()

	f := &findings{}
	ends := func(kind, name string, expire int64, change string) {
		switch {
		case expire == 0:
		case expire <= a.now.Unix():
			f.add(notice, kind+"_expired", kind, name, "", fmt.Sprintf("%s %s stopped working on %s: what still signs in with it is refused; %s gives it a new day, or remove it", kind, name, expiryText(expire), change))
		case expire <= soonSeconds:
			f.add(warning, kind+"_expiring", kind, name, "", fmt.Sprintf("%s %s stops working on %s, within %d days: %s gives it a later day", kind, name, expiryText(expire), days, change))
		}
	}
	for _, u := range res.Answer {
		f.checked++
		if !bool(u.Enable) {
			continue
		}

		ends("user", u.Userid, u.Expire, "user_update")
		if userRowOf(u).Locked {
			f.add(warning, "user_locked", "user", u.Userid, "", fmt.Sprintf("user %s's second factor is locked after too many wrong tries, so it cannot sign in: user_update with unlock unlocks it", u.Userid))
		}
		for _, t := range u.Tokens {
			f.checked++
			ends("token", u.Userid+"!"+t.Tokenid, t.Expire, "token_update")
		}
	}

	return f, nil
}

func registerAccessAudit(r *registry) {
	type accessAuditIn struct {
		Days int `json:"days,omitempty" jsonschema:"how near its end a user or token is reported, in days; 30 unless given"`
		mcpregistry.PageIn
	}
	add(r, readTool, &mcp.Tool{
		Name:        "audit_access",
		Description: "Find what is wrong with who may sign in: a user or API token that has stopped working or soon will, and a user whose second factor is locked.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in accessAuditIn) (*mcp.CallToolResult, auditOut, error) {
		f, err := accessAudit{now: time.Now(), days: in.Days}.run(ctx, r)
		if err != nil {
			return nil, auditOut{}, err
		}

		return nil, f.answer(in.PageIn), nil
	})
}
