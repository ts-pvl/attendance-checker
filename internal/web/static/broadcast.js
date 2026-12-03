// The new-broadcast form: show only the part of the audience that is chosen,
// and press "send" only once. Without JavaScript every part is visible and
// the form still works.
document.addEventListener('DOMContentLoaded', function () {
  var form = document.querySelector('[data-bc-form]');
  if (form) {
    var update = function () {
      var checked = form.querySelector('input[name=aud]:checked');
      var kind = checked ? checked.value : '';
      form.querySelectorAll('[data-aud]').forEach(function (el) {
        el.hidden = el.getAttribute('data-aud') !== kind;
      });
    };
    form.addEventListener('change', function (e) {
      if (e.target.name === 'aud') update();
    });
    update();
  }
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
