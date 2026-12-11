# Picker

Template `internal/web/templates/broadcast_new.html`, script
`internal/web/static/broadcast.js`, styles `.bc-pk*` in `dash.css`.

* The server renders every student as a checkbox `name="ids"`, so the form
  works without JavaScript. JS adds search, chips, tray and ranges.
* Search by name or school group; group chips; "show leavers" toggle
  (leavers are hidden unless toggled or already ticked); select shown / clear.
* Group header checkbox acts on the people currently in sight.
* Shift+click ticks a range. Enter in the search box does not submit.
* A tray lists the chosen people; the x untoggles one.
* People without Telegram are shown, disabled, with a "no Telegram" label.
* The preview button shows the count and is disabled while the list is empty
  or the text is too long.
* Strict CSP: no inline script or style; behaviour only in `broadcast.js`.
