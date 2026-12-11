# Storage

Migration 5 (`schemaBroadcastGroups` in `internal/store/schema_broadcast.go`):

* `broadcast_groups(id, name, created_at, created_by, updated_at)`, unique
  index on `lower(name)`.
* `broadcast_group_members(group_id, student_id)`, cascade on group delete.
* `broadcasts.group_id` (ON DELETE SET NULL) and `broadcasts.group_name`.

The `audience_kind` CHECK (`student, group, all, active, left`) is not changed:
rebuilding `broadcasts` with foreign keys on would cascade-delete
`broadcast_recipients`. So both new kinds are stored as `student`:

* arg = normalized comma-separated ids (`ParseIDs` / `JoinIDs`);
* saved group: `group_id` and `group_name` set; one-off list: empty `group_name`.

Reading maps back: `student` with a group name or a comma in the arg is
`KindPicked`/`KindCustom` as above; a single id with no group is `KindStudent`.
