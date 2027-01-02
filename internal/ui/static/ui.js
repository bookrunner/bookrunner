(function () {
  function localize(root) {
    (root || document).querySelectorAll("time[datetime]").forEach(function (el) {
      var value = el.getAttribute("datetime");
      if (!value) return;
      var date = new Date(value);
      if (isNaN(date.getTime())) return;
      el.textContent = date.toLocaleString();
    });
  }

  function refresh() {
    if (document.hidden) return;
    fetch(location.href, { credentials: "same-origin" })
      .then(function (res) {
        if (!res.ok && res.status !== 404) throw new Error("refresh failed");
        return res.text();
      })
      .then(function (html) {
        var parsed = new DOMParser().parseFromString(html, "text/html");
        var ids = ["status", "stale", "content"];
        if (!ids.every(function (id) { return parsed.getElementById(id); })) {
          throw new Error("not a Bookrunner page");
        }
        var y = window.scrollY;
        ids.forEach(function (id) {
          document.getElementById(id).replaceWith(parsed.getElementById(id));
          localize(document.getElementById(id));
        });
        window.scrollTo(0, y);
        var notice = document.querySelector(".js-error");
        if (notice) notice.remove();
      })
      .catch(function () {
        if (document.querySelector(".js-error")) return;
        var p = document.createElement("p");
        p.className = "notice js-error";
        p.textContent = "The page could not be updated. Trying again.";
        document.body.insertBefore(p, document.getElementById("content"));
      });
  }

  localize(document);
  setInterval(refresh, 10000);
})();
