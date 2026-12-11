# Broadcasts: custom groups and hand-picked lists

Notes for whoever (human or Claude) works on this feature next.

| File | Contents |
|---|---|
| [picker.md](picker.md) | The people picker in the new-broadcast form |
| [groups.md](groups.md) | Saved groups vs. one-off lists, rules, repeat |
| [storage.md](storage.md) | Migration 5, how audiences are stored and read back |
| [history.md](history.md) | History filters, labels, journal |
| [testing.md](testing.md) | Tests, test roster, manual check |

Two ways to pick people in a broadcast:

* **One-off list** (`KindPicked`): kept only with that broadcast, shown in the
  history, never in the list of groups.
* **Saved group** (`KindCustom`): the user's own group, kept in the list
  "Broadcast groups" and reusable.

The one-student search (`/admin/broadcasts/students`) was removed; the picker
replaces it.
