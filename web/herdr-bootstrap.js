const e = new URL(window.__HERDR_ENTRY__ || "/builds/0.29.3-579-01547091cffe9820/index.html", location);
  e.search = location.search;
  e.hash = location.hash;
  location.replace(e);
