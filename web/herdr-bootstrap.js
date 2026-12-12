const e = new URL(window.__HERDR_ENTRY__ || "/builds/0.29.4-580-e8e562d916431a0a/index.html", location);
  e.search = location.search;
  e.hash = location.hash;
  location.replace(e);
