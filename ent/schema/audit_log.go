package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// AuditLog is an append-only record of account, authentication and mutating
// operations. Rows are written by the audit helper and never updated.
type AuditLog struct {
	ent.Schema
}

func (AuditLog) Fields() []ent.Field {
	return []ent.Field{
		field.Time("created_at").Default(time.Now).Immutable(),
		field.String("actor_type").Default("anonymous"),
		field.String("actor_id").Optional(),
		field.String("actor_username").Optional(),
		field.String("actor_role").Optional(),
		field.String("auth_method").Default("none"),
		field.String("ip").Optional(),
		field.String("user_agent").Optional(),
		field.String("action").NotEmpty(),
		field.String("entity_type").Optional(),
		field.String("entity_id").Optional(),
		field.String("summary").Optional(),
		field.Text("metadata").Optional(),
		field.String("outcome").Default("success"),
		field.Int("http_status").Optional(),
	}
}

func (AuditLog) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("created_at"),
		index.Fields("actor_type"),
		index.Fields("actor_id"),
		index.Fields("actor_username"),
		index.Fields("action"),
		index.Fields("entity_type", "entity_id"),
		index.Fields("ip"),
	}
}
