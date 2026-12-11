# History and journal

* Labels: "Chosen by hand: N", "Group "X"".
* Filters on the list page: audience kind `picked` / `custom`, and `cg=ID` for
  one saved group (shown only when saved groups exist). A broadcast to a
  deleted group is still found under `custom`.
* Journal (`audit_log`) holds sizes only, never names, ids or text:
  `broadcast.group.create|update|delete` "N members";
  `broadcast.create` "audience picked|custom, N recipients".
* A teacher sees the history read-only and cannot save or delete groups.
