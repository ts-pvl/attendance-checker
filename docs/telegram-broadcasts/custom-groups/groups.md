# Groups

Code: `internal/broadcast/groups.go`, handlers in `internal/web/broadcasts.go`.

* Save, change members, rename and delete from inside the form. The buttons use
  `formaction` and `formnovalidate`; the page is re-rendered (not redirected),
  so the typed message is kept. Delete takes the id from `?id=`.
* `?edit=ID` opens the picker with the group's people ticked.
* Name: 1..40 runes, no control characters, unique ignoring case (done in Go;
  SQLite `lower()` is ASCII only), and must not equal a school group name.
* Members must exist as students; at most `MaxPicked` (2000) ids.
* Anonymous list: just do not save it. Its ids live only in the broadcast row.
* Repeat: a saved group uses its current members if it still exists;
  otherwise the list kept in the history. Already-delivered people are skipped
  (`broadcast_delivered`).
* Deleting or renaming a group never rewrites old broadcasts (`group_name`
  keeps the name at send time).
* Preview carries a hash of the recipients; confirm re-plans and refuses if the
  group changed in between.
