// The new-broadcast form. Everything here is a convenience: without
// JavaScript every part of the form is visible and it still works.
//  - the audience: show only the part that is chosen;
//  - the message: a character counter and buttons that add the markup;
//  - the people picker: search, group filter, a tray of the chosen, ranges;
//  - saved groups: show who is in one, and change it in the picker.
// All the text it writes into the page is set with textContent.
(function () {
  var form;
  var over = false;   // the message is longer than Telegram allows
  var pickedN = 0;    // how many people are ticked in the picker

  function kind() {
    var c = form.querySelector('input[name=aud]:checked');
    return c ? c.value : '';
  }

  // The preview button: off for a message that is too long or a list of nobody,
  // and it shows how many people were chosen.
  function syncSubmit() {
    var b = form.querySelector('[data-bc-submit]');
    if (!b) return;
    var picked = kind() === 'picked';
    b.textContent = b.getAttribute('data-label') + (picked ? ' (' + pickedN + ')' : '');
    b.disabled = over || (picked && pickedN === 0);
  }

  function showAudience() {
    var k = kind();
    form.querySelectorAll('[data-aud]').forEach(function (el) {
      el.hidden = el.getAttribute('data-aud') !== k;
    });
    syncSubmit();
  }

  // ---- the message ----
  function setupMessage() {
    var box = form.querySelector('[data-bc-text]');
    var tools = form.querySelector('[data-bc-tools]');
    var counter = form.querySelector('[data-bc-count]');
    var max = parseInt(box.getAttribute('data-max'), 10) || 4096;

    function count() {
      var n = Array.from(box.value).length;
      counter.textContent = n + ' / ' + max;
      counter.classList.toggle('warn', n > max * 0.9 && n <= max);
      counter.classList.toggle('over', n > max);
      over = n > max;
      syncSubmit();
    }
    function markdown() {
      var f = form.querySelector('input[name=format]:checked');
      return !f || f.value === 'markdown';
    }
    function edit(start, end, text, selStart, selEnd) {
      box.focus();
      box.setRangeText(text, start, end, 'end');
      box.setSelectionRange(selStart, selEnd);
      count();
    }
    tools.addEventListener('click', function (e) {
      var b = e.target.closest('button');
      if (!b) return;
      var s = box.selectionStart, t = box.selectionEnd, sel = box.value.slice(s, t);
      if (b.hasAttribute('data-wrap')) {
        var m = b.getAttribute('data-wrap');
        edit(s, t, m + sel + m, s + m.length, s + m.length + sel.length);
      } else if (b.hasAttribute('data-link')) {
        var url = 'https://';
        var urlAt = s + sel.length + 3;
        edit(s, t, '[' + sel + '](' + url + ')', urlAt, urlAt + url.length);
      } else if (b.hasAttribute('data-list')) {
        var from = box.value.lastIndexOf('\n', s - 1) + 1;
        var listed = box.value.slice(from, t || s).split('\n').map(function (l) { return '- ' + l; }).join('\n');
        edit(from, t || s, listed, from + listed.length, from + listed.length);
      }
    });
    box.addEventListener('input', count);
    form.addEventListener('change', function (e) {
      if (e.target.name === 'format') tools.hidden = !markdown();
    });
    tools.hidden = !markdown();
    count();
  }

  // ---- the people picker ----
  function setupPicker() {
    var root = form.querySelector('[data-picker]');
    if (!root) return null;
    root.classList.add('is-js');
    var list = root.querySelector('[data-pk-list]');
    var persons = Array.prototype.slice.call(root.querySelectorAll('.bc-person'));
    var sections = Array.prototype.slice.call(root.querySelectorAll('[data-pk-section]'));
    var search = root.querySelector('[data-pk-search]');
    var leftToggle = root.querySelector('[data-pk-left]');
    var chips = Array.prototype.slice.call(root.querySelectorAll('[data-pk-group]'));
    var tags = root.querySelector('[data-pk-tags]');
    var emptyMsg = root.querySelector('[data-pk-empty]');
    var countEl = root.querySelector('[data-pk-count]');
    var shownEl = form.querySelector('[data-pk-shown]');
    var nothing = root.querySelector('[data-pk-nothing]');
    var badge = form.querySelector('[data-pk-badge]');
    var tRemove = root.getAttribute('data-t-remove') || '%s';
    var tShown = root.getAttribute('data-t-shown') || '%s';
    var activeGroup = '';
    var last = null; // the row clicked last, for ranges

    function box(p) { return p.querySelector('input[type=checkbox]'); }
    function fold(s) { return s.toLowerCase().replace(/ё/g, 'е'); }
    function selectable(p) { return !box(p).disabled; }
    function shown() { return persons.filter(function (p) { return !p.hidden && selectable(p); }); }

    function applyFilter() {
      var words = fold(search.value).split(/\s+/).filter(Boolean);
      var n = 0;
      persons.forEach(function (p) {
        var q = p.getAttribute('data-q');
        var ok = words.every(function (w) { return q.indexOf(w) !== -1; });
        if (ok && activeGroup && p.getAttribute('data-group') !== activeGroup) ok = false;
        // Leavers stay out of sight unless asked for, or already ticked.
        if (ok && p.hasAttribute('data-left') && !leftToggle.checked && !box(p).checked) ok = false;
        p.hidden = !ok;
        if (ok) n++;
      });
      sections.forEach(function (s) { s.hidden = !s.querySelector('.bc-person:not([hidden])'); });
      nothing.hidden = n !== 0;
      shownEl.textContent = tShown.replace('%s', n);
      refreshHeads();
    }

    // The boxes in the headers of the groups, and their counts.
    function refreshHeads() {
      sections.forEach(function (s) {
        var all = Array.prototype.slice.call(s.querySelectorAll('.bc-person')).filter(selectable);
        var ticked = all.filter(function (p) { return box(p).checked; }).length;
        s.querySelector('[data-pk-gcount]').textContent = ticked + '/' + all.length;
        // The group's box speaks for the people in sight, as clicking it acts on them.
        var seen = all.filter(function (p) { return !p.hidden; });
        var seenTicked = seen.filter(function (p) { return box(p).checked; }).length;
        var head = s.querySelector('[data-pk-gall]');
        head.checked = seen.length > 0 && seenTicked === seen.length;
        head.indeterminate = seenTicked > 0 && seenTicked < seen.length;
      });
    }

    function refresh() {
      var on = persons.filter(function (p) { return box(p).checked && selectable(p); });
      pickedN = on.length;
      countEl.textContent = pickedN;
      if (badge) badge.textContent = pickedN;
      emptyMsg.hidden = pickedN > 0;
      while (tags.firstChild) tags.removeChild(tags.firstChild);
      on.forEach(function (p) {
        var name = p.getAttribute('data-name');
        var li = document.createElement('li');
        var label = document.createElement('span');
        label.textContent = name;
        var x = document.createElement('button');
        x.type = 'button';
        x.textContent = '×';
        x.setAttribute('aria-label', tRemove.replace('%s', name));
        x.addEventListener('click', function () {
          box(p).checked = false;
          applyFilter();
          refresh();
        });
        li.appendChild(label);
        li.appendChild(x);
        tags.appendChild(li);
      });
      refreshHeads();
      syncSubmit();
    }

    search.addEventListener('input', applyFilter);
    search.addEventListener('keydown', function (e) {
      if (e.key === 'Enter') e.preventDefault(); // Enter must not send the form
      if (e.key === 'Escape' && search.value) { search.value = ''; applyFilter(); }
    });
    leftToggle.addEventListener('change', applyFilter);
    chips.forEach(function (c) {
      c.addEventListener('click', function () {
        var g = c.getAttribute('data-pk-group');
        activeGroup = activeGroup === g ? '' : g;
        chips.forEach(function (o) { o.setAttribute('aria-pressed', o.getAttribute('data-pk-group') === activeGroup ? 'true' : 'false'); });
        applyFilter();
      });
    });
    root.querySelector('[data-pk-all]').addEventListener('click', function () {
      shown().forEach(function (p) { box(p).checked = true; });
      refresh();
    });
    root.querySelector('[data-pk-none]').addEventListener('click', function () {
      persons.forEach(function (p) { box(p).checked = false; });
      applyFilter();
      refresh();
    });
    // A tick, or Shift+tick for everything between this and the last one.
    list.addEventListener('click', function (e) {
      var t = e.target;
      if (!t.matches) return;
      if (t.matches('[data-pk-gall]')) { // the group's box: whoever of it is in sight
        var s = t.closest('[data-pk-section]');
        Array.prototype.slice.call(s.querySelectorAll('.bc-person')).filter(function (p) { return !p.hidden && selectable(p); })
          .forEach(function (p) { box(p).checked = t.checked; });
        refresh();
        return;
      }
      if (!t.matches('input[name=ids]')) return;
      var cur = t.closest('.bc-person');
      var vis = shown();
      if (e.shiftKey && last && vis.indexOf(last) !== -1 && vis.indexOf(cur) !== -1) {
        var a = vis.indexOf(last), b = vis.indexOf(cur);
        vis.slice(Math.min(a, b), Math.max(a, b) + 1).forEach(function (p) { box(p).checked = t.checked; });
      }
      last = cur;
      refresh();
    });

    // A leaver who is ticked must be in sight.
    if (persons.some(function (p) { return p.hasAttribute('data-left') && box(p).checked; })) leftToggle.checked = true;
    applyFilter();
    refresh();

    return {
      // Tick exactly these people (a saved group being changed).
      set: function (ids) {
        var want = {};
        ids.split(',').forEach(function (i) { if (i) want[i] = true; });
        persons.forEach(function (p) { box(p).checked = selectable(p) && !!want[box(p).value]; });
        if (persons.some(function (p) { return p.hasAttribute('data-left') && box(p).checked; })) leftToggle.checked = true;
        search.value = '';
        activeGroup = '';
        chips.forEach(function (o) { o.setAttribute('aria-pressed', 'false'); });
        applyFilter();
        refresh();
      },
      root: root
    };
  }

  // ---- saved groups ----
  function setupGroups(picker) {
    var sel = form.querySelector('[data-custom-select]');
    var blocks = Array.prototype.slice.call(form.querySelectorAll('[data-members-of]'));
    if (sel) {
      var showMembers = function () {
        blocks.forEach(function (b) {
          var on = b.getAttribute('data-members-of') === sel.value;
          b.hidden = !on;
          if (on) b.open = true;
        });
      };
      sel.addEventListener('change', showMembers);
      showMembers();
    }
    if (!picker) return;
    var gid = form.querySelector('[data-gid]');
    var name = form.querySelector('[data-gname]');
    var banner = form.querySelector('[data-pk-editing]');
    var saveNew = form.querySelector('[data-pk-save-new]');
    var saveUpd = form.querySelector('[data-pk-save-upd]');
    var del = form.querySelector('[data-pk-delete]');

    // The save buttons follow whether a saved group is being changed.
    function syncSave() {
      var editing = !!gid.value;
      banner.hidden = !editing;
      saveNew.hidden = editing;
      saveUpd.hidden = !editing;
      del.hidden = !editing;
      if (editing) del.formAction = '/admin/broadcasts/groups/delete?id=' + encodeURIComponent(gid.value);
    }
    form.addEventListener('click', function (e) {
      var edit = e.target.closest && e.target.closest('[data-edit]');
      if (edit) { // change a saved group in the picker, keeping the message as typed
        e.preventDefault();
        var radio = form.querySelector('input[name=aud][value=picked]');
        radio.checked = true;
        showAudience();
        picker.set(edit.getAttribute('data-ids'));
        gid.value = edit.getAttribute('data-gid');
        name.value = edit.getAttribute('data-name');
        syncSave();
        picker.root.scrollIntoView({ behavior: 'smooth', block: 'start' });
        return;
      }
      if (e.target.closest && e.target.closest('[data-pk-newgroup]')) {
        gid.value = '';
        name.value = '';
        syncSave();
        name.focus();
      }
    });
    syncSave();
  }

  document.addEventListener('DOMContentLoaded', function () {
    form = document.querySelector('[data-bc-form]');
    if (!form) return;
    form.addEventListener('change', function (e) {
      if (e.target.name === 'aud') showAudience();
    });
    setupMessage();
    var picker = setupPicker();
    setupGroups(picker);
    showAudience();
  });
})();

// A button that deletes asks first (a form-level data-confirm covers forms).
document.addEventListener('click', function (e) {
  var b = e.target.closest && e.target.closest('button[data-confirm]');
  if (b && !window.confirm(b.getAttribute('data-confirm'))) e.preventDefault();
});

// A second click on a confirm button must not send a second request. The
// server also refuses a repeated confirmation; this only avoids the wait.
document.addEventListener('submit', function (e) {
  var f = e.target;
  if (!f.hasAttribute('data-once')) return;
  if (f.dataset.sent) { e.preventDefault(); return; }
  f.dataset.sent = '1';
  setTimeout(function () {
    f.querySelectorAll('button').forEach(function (b) { b.disabled = true; });
  }, 0);
});
