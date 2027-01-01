const e = new URL(window.__HERDR_ENTRY__ || "/builds/0.30.1-583-a15c69e984dc3d45/index.html", location);
  e.search = location.search;
  e.hash = location.hash;
  location.replace(e);
