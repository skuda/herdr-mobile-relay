const e = new URL(window.__HERDR_ENTRY__ || "/builds/0.30.1-583-0d0e3401df8cdd72/index.html", location);
  e.search = location.search;
  e.hash = location.hash;
  location.replace(e);
