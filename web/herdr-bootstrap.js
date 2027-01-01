const e = new URL(window.__HERDR_ENTRY__ || "/builds/0.30.1-583-b756b620ec8b1eb6/index.html", location);
  e.search = location.search;
  e.hash = location.hash;
  location.replace(e);
