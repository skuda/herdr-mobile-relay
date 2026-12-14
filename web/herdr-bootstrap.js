const e = new URL(window.__HERDR_ENTRY__ || "/builds/0.29.4-581-a9ac190f534c1b64/index.html", location);
  e.search = location.search;
  e.hash = location.hash;
  location.replace(e);
