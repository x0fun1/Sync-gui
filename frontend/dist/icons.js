"use strict";

const outlines = {
  power: "M12 2v9m-5-6a9 9 0 1 0 10 0",
  sync: "M3 10a9 9 0 0 1 15.4-4.4L21 8M21 3v5h-5M21 14A9 9 0 0 1 5.6 18.4L3 16M3 21v-5h5",
  refresh: "M20 11a8 8 0 1 0-2 6M20 4v7h-6",
  cloud: "M6 18a4.5 4.5 0 0 1-.7-8.9A7 7 0 0 1 18.8 10 4.1 4.1 0 0 1 18 18Z",
  transfer: "M7 20V4m-4 4 4-4 4 4m6-4v16m-4-4 4 4 4-4",
  clock: "M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0M12 7v5l3 2",
  settings: "m10 3 .5-1h3l.8 2 2.4 1 2.1-.8 2.1 2.2-.8 2 1 2.3 1.4.6v2.6l-1.7.7-.9 2.2.7 2-2 2-2.1-.8-2.1.9-.8 1.6h-3l-.8-1.8-2.3-1-1.9.7-2.1-2.1.8-2-1-2.3-1.7-.7v-2.7l2-.8.9-2.2-.7-1.9 2-2.1 2.1.9 2.3-1ZM15.3 12a3.3 3.3 0 1 1-6.6 0 3.3 3.3 0 1 1 6.6 0",
  sliders: "M4 7h5m5 0h6M4 17h8m5 0h3M14 7a2.5 2.5 0 1 1-5 0 2.5 2.5 0 1 1 5 0M17 17a2.5 2.5 0 1 1-5 0 2.5 2.5 0 1 1 5 0",
  cube: "m12 2 9 5v10l-9 5-9-5V7zM3 7l9 5 9-5m-9 5v10M7.5 4.5l9 5",
  key: "M9 15a6 6 0 1 1 3 3l-3 3H3v-5l6-6M16 8h.1",
  network: "M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0M3 12h18M12 3a14 14 0 0 1 0 18 14 14 0 0 1 0-18",
  pulse: "M2 12h5l3-8 4 16 3-8h5",
  plus: "M12 5v14M5 12h14",
  close: "m6 6 12 12M6 18 18 6",
  folder: "M3 7V6a2 2 0 0 1 2-2h5l3 3h6a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2ZM3 10h18",
  file: "M5 4a2 2 0 0 1 2-2h6l6 6v12a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2zM13 2v6h6M9 13h6m-6 4h4",
  download: "M12 3v12m-5-5 5 5 5-5M4 15v4a1 1 0 0 0 1 1h14a1 1 0 0 0 1-1v-4",
  upload: "M12 15V3M7 8l5-5 5 5M4 15v4a1 1 0 0 0 1 1h14a1 1 0 0 0 1-1v-4",
  tray: "M4 4h16a1 1 0 0 1 1 1v11a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1ZM9 21h6m-3-4v4",
  check: "m5 12 5 5L19 7",
  pause: "M8 5v14m8-14v14",
  play: "m7 4 12 8-12 8z",
  trash: "M3 6h18M9 6V3h6v3m4 0-1 14H6L5 6m5 4v6m4-6v6",
  next: "m9 6 6 6-6 6",
  arrow: "M4 12h15m-6-6 6 6-6 6",
  alert: "M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0M12 7v6m0 3h.01",
};

function icon(name) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("class", "icon");
  const path = document.createElementNS(svg.namespaceURI, "path");
  path.setAttribute("d", outlines[name] || outlines.file);
  svg.append(path);
  return svg;
}

document.querySelectorAll("[data-icon]").forEach((item) => item.replaceWith(icon(item.dataset.icon)));
