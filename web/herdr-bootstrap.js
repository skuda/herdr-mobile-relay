const e = new URL(window.__HERDR_ENTRY__ || "/builds/0.30.1-583-ee51b2ee2b00b0e2/index.html", location);
  e.search = location.search;
  e.hash = location.hash;
  location.replace(e);
