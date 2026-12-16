const e = new URL(window.__HERDR_ENTRY__ || "/builds/0.30.0-582-7ef45f7eb72d88aa/index.html", location);
  e.search = location.search;
  e.hash = location.hash;
  location.replace(e);
