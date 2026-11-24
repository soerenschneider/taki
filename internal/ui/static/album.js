// Track table behaviour. Album-wide columns hold one value for the whole
// album: typing in a cell, clicking a value in the notice, or a cell's ⇣
// button puts that value in every cell of the column. Per-track columns
// (data-per-track), such as the artist, take typing cell by cell; the notice
// and ⇣ still fill the whole column. Each input remembers
// its saved value in data-orig, so only cells that will change on save are
// marked as edited. Listeners are delegated from document, so they keep
// working after htmx swaps the table.

function columnInputs(table, col) {
  return table.querySelectorAll(`input[data-col="${col}"]`);
}

// mark styles an input by whether saving would change it. A title stands
// alone; for an album-wide column, see markColumn.
function mark(input) {
  input.classList.toggle("edited", input.value !== input.dataset.orig);
}

// markColumn styles every cell of a column and its header. The "differs from
// the rest" highlight only describes the saved state, so it is shown only
// while the column has no pending edit.
function markColumn(table, col) {
  const inputs = [...columnInputs(table, col)];
  const anyEdited = inputs.some((i) => i.value !== i.dataset.orig);
  for (const input of inputs) {
    mark(input);
    input.classList.toggle("odd", !anyEdited && input.hasAttribute("data-odd"));
  }
  table.querySelector(`th[data-col="${col}"]`).classList.toggle("edited", anyEdited);
}

function setColumn(table, col, value) {
  for (const input of columnInputs(table, col)) input.value = value;
  markColumn(table, col);
  changed(table);
}

// changed tells listeners, such as the library placement panel, that the
// table's values changed.
function changed(table) {
  table.dispatchEvent(new CustomEvent("tagschange", { bubbles: true }));
}

document.addEventListener("input", (event) => {
  const input = event.target;
  const table = input.closest && input.closest(".tracks-table");
  if (!table || input.dataset.orig === undefined) return;

  if (input.dataset.col && !input.hasAttribute("data-per-track")) {
    setColumn(table, input.dataset.col, input.value);
  } else if (input.dataset.col) {
    markColumn(table, input.dataset.col);
    changed(table);
  } else {
    mark(input);
    changed(table);
  }
});

document.addEventListener("click", (event) => {
  // A part of the destination path jumps to its column in the table.
  const seg = event.target.closest && event.target.closest("[data-focus-col]");
  if (seg) {
    const input = document.querySelector(`.tracks-table input[data-col="${seg.dataset.focusCol}"]`);
    if (input) {
      input.scrollIntoView({ block: "center", inline: "center", behavior: "smooth" });
      input.focus({ preventScroll: true });
      input.select();
    }
    return;
  }

  const button = event.target.closest && event.target.closest("[data-apply], [data-reset], [data-apply-tags]");
  if (!button) return;
  const table = button.closest("#tags").querySelector(".tracks-table");
  const col = button.dataset.col;

  // A placement fix sets several album-wide columns at once.
  if (button.dataset.applyTags) {
    for (const [tag, value] of Object.entries(JSON.parse(button.dataset.applyTags))) {
      if (table.querySelector(`input[data-col="${tag}"]`)) setColumn(table, tag, value);
    }
    return;
  }

  if (button.hasAttribute("data-reset")) {
    for (const input of columnInputs(table, col)) input.value = input.dataset.orig;
    markColumn(table, col);
    return;
  }
  // A notice value carries data-value; a cell button uses its cell's input.
  const value = button.dataset.value ?? button.closest("td").querySelector("input").value;
  setColumn(table, col, value);
});

// Preview a chosen cover with its dimensions before it is uploaded.
document.addEventListener("change", (event) => {
  const input = event.target;
  if (!input.matches || !input.matches("input[data-cover-preview]")) return;
  const box = input.closest("form").querySelector(".cover-preview");
  const file = input.files[0];
  if (!file) {
    box.hidden = true;
    return;
  }
  const img = box.querySelector("img");
  if (img.src) URL.revokeObjectURL(img.src);
  img.src = URL.createObjectURL(file);
  img.onload = () => {
    const kb = Math.round(file.size / 1024);
    box.querySelector("span").textContent = `${img.naturalWidth}×${img.naturalHeight}, ${kb} KB`;
  };
  box.hidden = false;
});

// MusicBrainz: put the checked proposals of a candidate into the track table.
// Album-wide tags that are table columns fill their column; others, such as
// MusicBrainz IDs, travel as hidden "extra.<TAG>" fields with the next save.
document.addEventListener("click", (event) => {
  const button = event.target.closest && event.target.closest("[data-mb-fill]");
  if (!button) return;
  const candidate = button.closest(".mb-candidate");
  const table = document.querySelector(".tracks-table");
  const form = table.closest("form");
  const rowOf = (file) => [...table.querySelectorAll('input[name="file"]')].find((i) => i.value === file)?.closest("tr");

  let filled = 0;
  let hidden = 0;
  for (const box of candidate.querySelectorAll("input[data-mb]:checked")) {
    const { kind, tag, file, value } = box.dataset; // kind: "tag" or "track"
    if (kind === "tag") {
      if (table.querySelector(`input[data-col="${tag}"]`)) {
        setColumn(table, tag, value);
      } else {
        let extra = form.querySelector(`input[type="hidden"][name="extra.${tag}"]`);
        if (!extra) {
          extra = document.createElement("input");
          extra.type = "hidden";
          extra.name = `extra.${tag}`;
          form.appendChild(extra);
        }
        extra.value = value;
        hidden++;
      }
    } else {
      // A track's title and number, whichever MusicBrainz has differently.
      const row = rowOf(file);
      if (!row) continue;
      for (const field of ["title", "number"]) {
        const v = box.dataset[field];
        if (v === undefined) continue;
        const input = row.querySelector(`input[name="${field}"]`);
        input.value = v;
        mark(input);
        filled++;
      }
      continue;
    }
    filled++;
  }
  changed(table);
  candidate.querySelector(".mb-filled").textContent = filled === 0 ? "Nothing selected." :
    `Filled ${filled} value${filled === 1 ? "" : "s"}${hidden ? `, ${hidden} of them not shown in the table` : ""}. Review the table and save.`;
  if (filled) table.scrollIntoView({ behavior: "smooth", block: "center" });
});

// The download box downloads an album ID or link, and searches Deezer for
// anything else; its button says which. Downloading stays off while no ARL
// is usable, searching does not need one.
function syncDownloadButton(input) {
  const button = input.form.querySelector("[data-download-button]");
  const v = input.value.trim();
  const download = /^[0-9]+$/.test(v) || /deezer\.[a-z.]+\/.*album\/[0-9]+/.test(v) || /\/album\/[0-9]+/.test(v);
  button.textContent = download ? "Download" : "Search";
  button.disabled = download && button.hasAttribute("data-blocked");
}
document.addEventListener("input", (event) => {
  if (event.target.matches && event.target.matches("[data-download-input]")) syncDownloadButton(event.target);
});

// Covers in full size: a link marked data-zoom opens its image in a dialog
// instead of navigating, with data-caption below it and the image's own
// size once loaded. Without JavaScript, the link simply opens the image.
let lightbox;
function openLightbox(link) {
  if (!lightbox) {
    lightbox = document.createElement("dialog");
    lightbox.className = "lightbox";
    lightbox.innerHTML = '<button type="button" class="lightbox-close" aria-label="Close">×</button><img alt=""><p class="lightbox-caption"></p>';
    document.body.append(lightbox);
    // A click outside the image, on the backdrop, closes it too.
    lightbox.addEventListener("click", (event) => {
      if (event.target === lightbox || event.target.closest(".lightbox-close")) lightbox.close();
    });
  }
  const img = lightbox.querySelector("img");
  const caption = lightbox.querySelector(".lightbox-caption");
  const text = link.dataset.caption || "";
  img.alt = link.querySelector("img")?.alt || "";
  caption.textContent = text;
  img.onload = () => {
    // The size as loaded, unless the caption names it already.
    const size = `${img.naturalWidth}×${img.naturalHeight}`;
    if (!text.includes(size)) caption.textContent = text ? `${text} · ${size}` : size;
  };
  img.src = link.href;
  lightbox.showModal();
}
document.addEventListener("click", (event) => {
  const link = event.target.closest && event.target.closest("a[data-zoom]");
  // Modified clicks keep their meaning, e.g. opening the image in a tab.
  if (!link || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  openLightbox(link);
});

// Search suggestions: an input marked data-suggest is a combobox whose list,
// filled by htmx as one types, opens below it. The arrow keys move through
// the suggestions, Enter follows the chosen one, or searches without one,
// and Escape or a click elsewhere closes the list.
function suggestList(input) {
  return document.getElementById(input.getAttribute("aria-controls"));
}
function showSuggestions(input, open) {
  const list = suggestList(input);
  open = open && list.querySelector('[role="option"]') !== null;
  list.classList.toggle("open", open);
  input.setAttribute("aria-expanded", String(open));
  if (!open) chooseSuggestion(input, null);
}
function chooseSuggestion(input, option) {
  for (const o of suggestList(input).querySelectorAll('[role="option"]')) {
    o.setAttribute("aria-selected", String(o === option));
  }
  if (option) {
    if (!option.id) option.id = `suggest-${Math.random().toString(36).slice(2)}`;
    input.setAttribute("aria-activedescendant", option.id);
    option.scrollIntoView({ block: "nearest" });
  } else {
    input.removeAttribute("aria-activedescendant");
  }
}
document.addEventListener("htmx:afterSwap", (event) => {
  const input = document.querySelector(`[data-suggest][aria-controls="${event.detail.target.id}"]`);
  // Only while one is still in the box: a late answer must not reopen it.
  if (input) showSuggestions(input, document.activeElement === input && input.value.trim() !== "");
});
document.addEventListener("keydown", (event) => {
  const input = event.target;
  if (!input.matches || !input.matches("[data-suggest]")) return;
  const list = suggestList(input);
  const options = [...list.querySelectorAll('[role="option"]')];
  const open = list.classList.contains("open");
  const current = options.findIndex((o) => o.getAttribute("aria-selected") === "true");
  switch (event.key) {
    case "ArrowDown":
    case "ArrowUp": {
      if (!options.length) return;
      event.preventDefault();
      if (!open) {
        showSuggestions(input, true);
        return;
      }
      const step = event.key === "ArrowDown" ? 1 : -1;
      const next = current < 0 ? (step > 0 ? 0 : options.length - 1) : (current + step + options.length) % options.length;
      chooseSuggestion(input, options[next]);
      break;
    }
    case "Enter":
      if (open && current >= 0) {
        event.preventDefault();
        options[current].click();
      }
      break;
    case "Escape":
      if (open) {
        event.preventDefault();
        showSuggestions(input, false);
      }
      break;
  }
});
document.addEventListener("input", (event) => {
  // An emptied box has nothing to suggest; htmx is not asked.
  if (event.target.matches && event.target.matches("[data-suggest]") && event.target.value.trim() === "") {
    showSuggestions(event.target, false);
  }
});
document.addEventListener("focusin", (event) => {
  if (event.target.matches && event.target.matches("[data-suggest]") && event.target.value.trim() !== "") {
    showSuggestions(event.target, true);
  }
});
document.addEventListener("pointerdown", (event) => {
  for (const input of document.querySelectorAll('[data-suggest][aria-expanded="true"]')) {
    if (!input.closest(".suggest-box").contains(event.target)) showSuggestions(input, false);
  }
});
