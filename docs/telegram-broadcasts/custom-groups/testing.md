# Testing

Expected values are computed by hand from the test roster, never by calling the
code under test. Roster `school()`: 1 Alice (A, Telegram), 2 Bob (A, Telegram),
3 Carol (B, Telegram), 4 Dave (B, no Telegram), 5 Erin (C, left),
6-8 more leavers.

* `internal/broadcast`: `groups_test.go`, `filter_test.go`, `audience_test.go`.
* `internal/store`: `TestMigrationGroupsKeepsBroadcasts`, `TestGroupSchemaRules`.
* `internal/web`: `TestBroadcastPicker`, `...AnonymousList`,
  `...GroupLifecycle`, `...GroupRefusals`, `...RepeatOfLists`.
* Mutations were checked on purpose (unreachable count, id normalization,
  case-insensitive names, repeat, kept ticks, kept message).
* `platform.TestFetch` fails on main too (time zone formatting); not related.
* Manual: `PORT=18080 BOT_TOKEN=000000:devfake BOT_USERNAME=DevFakeBot make dev`.
  Do not run `make smoke` at the same time (shared `dist/attendance`).
