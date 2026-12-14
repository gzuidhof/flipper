// Live dashboard: view mode, live updates over server-sent events, check pings, tooltips, the server
// detail panel and copy buttons.
(() => {
    const storage = {
        get(key) { try { return localStorage.getItem(key); } catch { return null; } },
        set(key, value) { try { localStorage.setItem(key, value); } catch { /* Not available. */ } },
    };

    // Clock times are shown in the viewer's time zone, or in UTC: a setting near the footer, for all pages.
    let utc = storage.get("flipper.timeZone") === "utc";
    const zone = () => (utc ? { timeZone: "UTC" } : {});
    const fmtTime = (d) => d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit", ...zone() });
    const fmtHM = (d) => d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", ...zone() });
    const fmtDate = (d) => d.toLocaleDateString([], zone());
    const fmtDay = (d) => d.toLocaleDateString([], { weekday: "short", ...zone() });
    const fmtFull = (d) => d.toLocaleString([], zone()) + (utc ? " UTC" : "");
    const localizeIn = (roots) => {
        const today = fmtDate(new Date());
        for (const el of roots.flatMap((r) => [...r.querySelectorAll("time[datetime]")])) {
            const d = new Date(el.dateTime);
            el.title = fmtFull(d);
            if (el.hasAttribute("data-clock")) {
                el.textContent = fmtDate(d) === today ? fmtTime(d) : fmtDate(d) + " " + fmtTime(d);
            }
        }
    };
    let onTimeZoneChange = () => localizeIn([document]);
    const applyTimeZoneButtons = () => {
        for (const b of document.querySelectorAll("[data-time-zone]")) {
            b.setAttribute("aria-pressed", String((b.dataset.timeZone === "utc") === utc));
        }
    };
    document.addEventListener("click", (e) => {
        const button = e.target.closest("[data-time-zone]");
        if (!button) return;
        utc = button.dataset.timeZone === "utc";
        storage.set("flipper.timeZone", utc ? "utc" : "local");
        applyTimeZoneButtons();
        onTimeZoneChange();
    });
    applyTimeZoneButtons();

    // Filter forms (on the activity page) apply as soon as they change.
    document.addEventListener("change", (e) => {
        const form = e.target.closest && e.target.closest("form[data-autosubmit]");
        if (form) form.submit();
    });

    // Pages without the live dashboard, like the activity page, only show their times.
    if (!document.getElementById("dashboard")) {
        localizeIn([document]);
        return;
    }

    // Live updates are morphed into the page: elements that still match are kept and only their attributes and
    // text are updated. That keeps text selection, focus and hover working while the page updates every second.
    // Elements with an id or data-key are matched by it, others by their position and tag.
    const keyOf = (n) => (n.nodeType === Node.ELEMENT_NODE ? n.id || n.getAttribute("data-key") || null : null);
    const morphAttributes = (from, to) => {
        for (const { name } of [...from.attributes]) {
            if (!to.hasAttribute(name)) from.removeAttribute(name);
        }
        for (const { name, value } of to.attributes) {
            if (from.getAttribute(name) !== value) from.setAttribute(name, value);
        }
    };
    const morphNode = (from, to) => {
        if (from.nodeType === Node.ELEMENT_NODE) {
            // Elements the script fills itself (data-preserve) are left alone, and so are the views a live update
            // left out (data-omitted): it only has the view the page shows.
            if (from.hasAttribute("data-preserve") || (to.nodeType === Node.ELEMENT_NODE && to.hasAttribute("data-omitted"))) return;
            morphAttributes(from, to);
            // Parts of the charts (data-draw) are drawn by the script, see drawStrips.
            if (!from.hasAttribute("data-draw")) morphChildren(from, to);
        } else if (from.nodeValue !== to.nodeValue) {
            from.nodeValue = to.nodeValue;
        }
    };
    const morphChildren = (fromParent, toParent) => {
        // Keyed elements that are gone are removed first: otherwise every element after them is moved, and moving
        // an element restarts its CSS animations (like the fade-in of new results).
        const wanted = new Set();
        for (const child of toParent.children) {
            const key = keyOf(child);
            if (key) wanted.add(key);
        }
        const keyed = new Map();
        for (const child of [...fromParent.children]) {
            // Elements the script added (data-client) are not in the new HTML: remove them, they are added again.
            if (child.hasAttribute("data-client")) {
                child.remove();
                continue;
            }
            const key = keyOf(child);
            if (!key) continue;
            if (wanted.has(key)) keyed.set(key, child);
            else child.remove();
        }
        let cur = fromParent.firstChild;
        for (const next of [...toParent.childNodes]) {
            const key = keyOf(next);
            let match = null;
            if (key) {
                const found = keyed.get(key);
                if (found && found.tagName === next.tagName) match = found;
            } else if (cur && !keyOf(cur) && cur.nodeType === next.nodeType
                && (cur.nodeType !== Node.ELEMENT_NODE || cur.tagName === next.tagName)) {
                match = cur;
            }
            if (!match) {
                fromParent.insertBefore(next, cur);
                continue;
            }
            if (match === cur) cur = cur.nextSibling;
            else fromParent.insertBefore(match, cur);
            morphNode(match, next);
        }
        while (cur) {
            const after = cur.nextSibling;
            cur.remove();
            cur = after;
        }
    };
    const morphInto = (parent, html) => {
        const tpl = document.createElement("template");
        tpl.innerHTML = html;
        morphChildren(parent, tpl.content);
    };

    // Parts of the charts are drawn from data in the page (as JSON) instead of being sent with every live update as
    // elements, which take several times the bytes: the result strips of the checks (see ResultsData), as bars for
    // all results or bubbles for the most recent ones, and the points of the latency charts (see ChartPointsData).
    // They are morphed like a live update, so a new result or point is added without restarting the animations of
    // the others.
    const jsonIn = (root, attr, key, cache) => {
        const id = attr + " " + key;
        if (!cache.has(id)) {
            const script = root.querySelector("script[" + attr + '="' + CSS.escape(key) + '"]');
            let data = null;
            try { data = script && JSON.parse(script.textContent); } catch { /* Drawn empty. */ }
            cache.set(id, data);
        }
        return cache.get(id);
    };
    const diamond = (d) => "M0 -" + d + "L" + d + " 0 0 " + d + "-" + d + " 0Z";
    const drawInto = (el, html, svg) => {
        const tpl = document.createElement("template");
        tpl.innerHTML = svg ? "<svg>" + html + "</svg>" : html;
        morphChildren(el, svg ? tpl.content.firstChild : tpl.content);
    };
    const drawStrips = (root) => {
        const cache = new Map();
        for (const el of root.querySelectorAll("[data-draw]")) {
            const kind = el.dataset.draw;
            if (kind === "points" || kind === "mini") {
                const host = el.closest("[data-points]");
                const data = host && jsonIn(root, "data-points-for", host.dataset.points, cache);
                const points = data?.p || [];
                if (kind === "points") {
                    const { r, d, color } = el.dataset;
                    drawInto(el, points.map(([start, , failures, , , x, y], i) =>
                        (y === null ? "" : '<circle class="g-chart-pt" data-key="p-' + start + '" cx="' + x + '" cy="' + y
                            + '" r="' + r + '" fill="' + color + '" data-tip data-b="' + i + '"></circle>')
                        + (failures ? '<path class="g-chart-fail" data-key="f-' + start + '" transform="translate(' + x + " "
                            + data.f + ')" d="' + diamond(d) + '" data-tip data-b="' + i + '"></path>' : "")).join(""), true);
                } else {
                    // Placed by percentage, so the stretching of the mini chart doesn't distort them.
                    const width = Number(el.dataset.width);
                    drawInto(el, points.filter((p) => p[2]).map(([start, , , , , x]) =>
                        '<svg class="mini-fail" data-key="f-' + start + '" x="' + (x / width * 100).toFixed(2)
                        + '%" y="5" width="1" height="1" overflow="visible"><path d="' + diamond(3.5) + '"></path></svg>').join(""), true);
                }
                continue;
            }
            const host = el.closest("[data-results]");
            if (!host) continue;
            const results = jsonIn(root, "data-results-for", host.dataset.results, cache)?.r || [];
            const seen = new Map();
            const resultKey = (r) => {
                const k = "r-" + r[0];
                const n = seen.get(k) || 0;
                seen.set(k, n + 1);
                return n ? k + "-" + n : k;
            };
            if (kind === "bars") {
                drawInto(el, results.map((r, i) =>
                    '<i class="' + (r[1] ? "ok" : "bad") + '" data-key="' + resultKey(r) + '" data-tip data-i="' + i + '"></i>').join(""), false);
            } else {
                const step = Number(el.dataset.step), first = Math.max(0, results.length - Number(el.dataset.max));
                const shown = results.slice(first);
                drawInto(el, shown.map((r, j) =>
                    '<circle class="g-bubble' + (r[1] ? "" : " g-bubble-bad") + '" cx="' + -(shown.length - 1 - j) * step
                    + '" r="' + el.dataset.r + '" data-key="' + resultKey(r) + '" data-tip data-i="' + (first + j) + '"></circle>').join(""), true);
            }
        }
    };

    const dash = document.querySelector(".dash");
    const live = document.getElementById("live");
    const target = document.getElementById("dashboard");
    const pings = document.getElementById("pings");
    const panel = document.getElementById("panel");
    const panelBody = document.getElementById("panel-body");
    // The dashboard and the detail panel are both updated live.
    const roots = [target, panelBody];
    // View mode and the expanded activity log live outside #dashboard, so they survive live updates.
    // Copy buttons in the graph go right after the name or IP they copy. SVG text doesn't flow, so they are placed
    // by measuring it; text in the hidden view can't be measured, so they are placed again when the view changes.
    function placeGraphCopies() {
        for (const g of target.querySelectorAll(".graph .g-copy")) {
            const prev = g.previousElementSibling;
            const text = prev && (prev.matches("text") ? prev : prev.querySelector("text"));
            const length = text ? text.getComputedTextLength() : 0;
            if (!length) continue;
            const x = Math.min(Number(text.getAttribute("x")) + length + 5, Number(g.dataset.maxX));
            g.setAttribute("transform", "translate(" + x.toFixed(1) + " " + g.dataset.y + ")");
        }
    }
    // The view to start in is set by a script in the page, before it is drawn. Only a view that is picked is
    // remembered, so narrow screens keep starting in the list until the graph is picked there.
    let reconnect = () => {}; // Set once the stream is set up, below.
    const setMode = (mode, remember) => {
        // Live updates have only the view the page shows, so the stream is opened again for the new one: its
        // first update brings the view up to date.
        const changed = dash.dataset.mode !== mode;
        dash.dataset.mode = mode;
        if (changed) reconnect();
        placeGraphCopies();
        pings.replaceChildren(); // They are placed for the other view.
        for (const b of document.querySelectorAll("[data-set-mode]")) {
            b.setAttribute("aria-pressed", String(b.dataset.setMode === mode));
        }
        if (remember) storage.set("flipper.view", mode);
    };
    setMode(["list", "compact"].includes(dash.dataset.mode) ? dash.dataset.mode : "graph", false);

    // The activity tab. The tabs are part of the live updates, so their selection is applied again after each.
    let activityTab = storage.get("flipper.activityTab") === "plans" ? "plans" : "all";
    const applyActivityTab = () => {
        dash.dataset.activityTab = activityTab;
        for (const b of dash.querySelectorAll("[data-activity-tab]")) {
            b.setAttribute("aria-selected", String(b.dataset.activityTab === activityTab));
        }
    };
    applyActivityTab();

    // The activity can be filtered on a group, and on problems (warnings and errors). The filters are part of the
    // live updates, so they are applied again after each. The collapsed log shows the first 10 events that match.
    let activityGroup = storage.get("flipper.activityGroup") || "";
    let problemsOnly = storage.get("flipper.problemsOnly") === "1";
    const collapsedEvents = 10;
    const applyActivityFilter = () => {
        // A group that isn't on the page (yet, e.g. right after Flipper restarts) shows all, but stays picked.
        const select = target.querySelector("[data-activity-group]");
        const group = select && [...select.options].some((o) => o.value === activityGroup) ? activityGroup : "";
        if (select) select.value = group;
        const problems = target.querySelector("[data-problems-only]");
        if (problems) problems.checked = problemsOnly;
        let shown = 0;
        for (const ev of target.querySelectorAll(".events > .event")) {
            const match = (!group || ev.dataset.group === group)
                && (!problemsOnly || ev.classList.contains("lvl-warning") || ev.classList.contains("lvl-error"));
            if (match) shown++;
            ev.classList.toggle("filtered-out", !match);
            ev.classList.toggle("ev-more", match && shown > collapsedEvents);
        }
        for (const plan of target.querySelectorAll(".plans > .plan")) {
            plan.classList.toggle("filtered-out", Boolean(group) && plan.dataset.group !== group);
        }
        dash.toggleAttribute("data-activity-ready", true);
        const none = target.querySelector(".events-none");
        if (none) none.hidden = shown > 0;
        const more = target.querySelector("[data-toggle-activity]");
        if (more) {
            more.hidden = shown <= collapsedEvents;
            const label = more.querySelector(".when-collapsed");
            if (label && shown > collapsedEvents) label.textContent = "Show " + (shown - collapsedEvents) + " more";
        }
        const all = target.querySelector(".activity-all-link");
        if (all) {
            const query = new URLSearchParams();
            if (group) query.set("group", group);
            if (problemsOnly) query.set("problems", "1");
            const qs = query.toString();
            all.href = "/activity" + (qs ? "?" + qs : "");
        }
    };
    dash.addEventListener("change", (e) => {
        if (e.target.matches("[data-activity-group]")) {
            activityGroup = e.target.value;
            storage.set("flipper.activityGroup", activityGroup);
        } else if (e.target.matches("[data-problems-only]")) {
            problemsOnly = e.target.checked;
            storage.set("flipper.problemsOnly", problemsOnly ? "1" : "0");
        } else {
            return;
        }
        applyActivityFilter();
    });

    // Groups can be collapsed to their header, remembered by group ID.
    let collapsedGroups = new Set();
    try { collapsedGroups = new Set(JSON.parse(storage.get("flipper.collapsedGroups") || "[]")); } catch { /* Ignore. */ }
    const applyGroupCollapse = () => {
        for (const group of target.querySelectorAll("section.group[data-key]")) {
            const collapsed = collapsedGroups.has(group.dataset.key);
            group.toggleAttribute("data-collapsed", collapsed);
            const toggle = group.querySelector("[data-toggle-group]");
            if (toggle) {
                toggle.setAttribute("aria-expanded", String(!collapsed));
                const name = group.querySelector(".group-title h2")?.textContent || "group";
                toggle.setAttribute("aria-label", (collapsed ? "Expand " : "Collapse ") + name);
            }
        }
    };
    dash.addEventListener("click", (e) => {
        const toggle = e.target.closest("[data-toggle-group]");
        if (!toggle) return;
        const key = toggle.closest("section.group").dataset.key;
        if (!collapsedGroups.delete(key)) collapsedGroups.add(key);
        storage.set("flipper.collapsedGroups", JSON.stringify([...collapsedGroups]));
        applyGroupCollapse();
        placeGraphCopies(); // The graph of an expanded group can be measured again.
    });

    // What-if simulations, by group ID: the servers whose health is simulated, "down" or "up". A group's simulator
    // is left alone by live updates (data-preserve), and loaded again after each while it is open.
    const sims = new Map();
    const simBox = (groupID) => target.querySelector('.simulator[data-group="' + CSS.escape(groupID) + '"]');
    const loadSim = async (groupID) => {
        const sim = sims.get(groupID);
        const box = simBox(groupID);
        if (!sim || !box) { sims.delete(groupID); return; }
        if (sim.loading) { sim.again = true; return; }
        sim.loading = true;
        const query = new URLSearchParams({ group: groupID });
        for (const health of ["down", "up"]) {
            const ids = [...sim.health].filter(([, h]) => h === health).map(([id]) => id);
            if (ids.length) query.set(health, ids.join(","));
        }
        try {
            const res = await fetch("/dashboard/simulate?" + query, { cache: "no-store", signal: AbortSignal.timeout(10000) });
            const html = res.ok ? await res.text() : '<p class="muted">Nothing to simulate yet: Flipper is still starting.</p>';
            if (sims.get(groupID) === sim) {
                morphInto(box, html);
                applySimDetails(box, sim);
            }
        } catch {
            // Keep what is shown, the next live update tries again.
        } finally {
            sim.loading = false;
            if (sim.again) { sim.again = false; loadSim(groupID); }
        }
    };
    // The list of moves is behind a toggle, remembered while the simulator is open.
    const applySimDetails = (box, sim) => {
        const details = box.querySelector(".sim-details");
        if (details) details.hidden = !sim.details;
        const toggle = box.querySelector("[data-toggle-sim-details]");
        if (toggle) {
            toggle.setAttribute("aria-expanded", String(Boolean(sim.details)));
            toggle.textContent = sim.details ? "Hide details" : "Details";
        }
    };
    const closeSim = (groupID) => {
        sims.delete(groupID);
        const box = simBox(groupID);
        if (box) { box.hidden = true; box.replaceChildren(); }
        applySimToggles();
    };
    const applySimToggles = () => {
        for (const button of target.querySelectorAll("[data-toggle-simulator]")) {
            const box = button.closest("section.group")?.querySelector(".simulator");
            button.setAttribute("aria-expanded", String(Boolean(box && sims.has(box.dataset.group))));
        }
    };
    dash.addEventListener("click", (e) => {
        const toggle = e.target.closest("[data-toggle-simulator]");
        if (toggle) {
            const box = toggle.closest("section.group").querySelector(".simulator");
            const groupID = box.dataset.group;
            if (sims.has(groupID)) { closeSim(groupID); return; }
            sims.set(groupID, { health: new Map(), details: false });
            // A collapsed group opens, to show its simulator.
            const group = toggle.closest("section.group");
            if (collapsedGroups.delete(group.dataset.key)) {
                storage.set("flipper.collapsedGroups", JSON.stringify([...collapsedGroups]));
                applyGroupCollapse();
            }
            box.hidden = false;
            box.innerHTML = '<p class="muted">Loading…</p>';
            applySimToggles();
            loadSim(groupID);
            return;
        }
        const close = e.target.closest("[data-close-simulator]");
        if (close) { closeSim(close.closest(".simulator").dataset.group); return; }
        const details = e.target.closest("[data-toggle-sim-details]");
        if (details) {
            const box = details.closest(".simulator");
            const sim = sims.get(box.dataset.group);
            if (sim) { sim.details = !sim.details; applySimDetails(box, sim); }
            return;
        }
        // A server's button above the diagram, or its box in the diagram.
        const server = e.target.closest("[data-sim-server]");
        if (server) {
            const box = server.closest(".simulator");
            const sim = sims.get(box.dataset.group);
            if (!sim) return;
            const id = server.dataset.simServer;
            // The button knows the server's real health. A healthy server fails, an unhealthy (or unknown) one
            // recovers; clicking again undoes it.
            const button = box.querySelector('button[data-sim-server="' + CSS.escape(id) + '"]');
            const status = server.dataset.status || (button && button.dataset.status);
            if (!sim.health.delete(id)) sim.health.set(id, status === "healthy" ? "down" : "up");
            loadSim(box.dataset.group);
        }
    });

    // Expanded plan diagrams, by plan key. Live updates render them closed, so they are opened again after each.
    const openPlans = new Set();
    const applyPlanToggles = () => {
        const shown = new Set();
        for (const plan of dash.querySelectorAll(".plan[data-key]")) {
            shown.add(plan.dataset.key);
            const open = openPlans.has(plan.dataset.key);
            plan.toggleAttribute("data-open", open);
            const diagram = plan.querySelector(".plan-diagram");
            if (diagram) diagram.hidden = !open;
            plan.querySelector("[data-toggle-plan]")?.setAttribute("aria-expanded", String(open));
        }
        // Forget plans that are no longer shown, so the set doesn't grow.
        for (const key of openPlans) {
            if (!shown.has(key)) openPlans.delete(key);
        }
    };
    document.addEventListener("click", (e) => {
        const mode = e.target.closest("[data-set-mode]");
        if (mode) setMode(mode.dataset.setMode, true);
        const toggle = e.target.closest("[data-toggle-plan]");
        if (toggle) {
            const key = toggle.closest(".plan").dataset.key;
            if (!openPlans.delete(key)) openPlans.add(key);
            applyPlanToggles();
        }
        const tab = e.target.closest("button[data-activity-tab]");
        if (tab) {
            activityTab = tab.dataset.activityTab;
            storage.set("flipper.activityTab", activityTab);
            applyActivityTab();
        }
        if (e.target.closest("[data-toggle-activity]")) {
            dash.dataset.activity = dash.dataset.activity === "all" ? "collapsed" : "all";
        }
    });

    const setLive = (state, text) => {
        live.dataset.state = state;
        live.querySelector(".live-text").textContent = text;
    };

    const fmtDur = (s) => {
        if (s < 60) return s + "s";
        if (s < 3600) return Math.floor(s / 60) + "m";
        if (s < 86400) return Math.floor(s / 3600) + "h " + Math.floor((s % 3600) / 60) + "m";
        return Math.floor(s / 86400) + "d " + Math.floor((s % 86400) / 3600) + "h";
    };
    const tick = () => {
        const now = Date.now();
        for (const el of roots.flatMap((r) => [...r.querySelectorAll("time[data-ago]")])) {
            const s = Math.max(0, Math.round((now - Date.parse(el.dateTime)) / 1000));
            el.textContent = el.dataset.ago === "dur" ? fmtDur(s) : s < 3 ? "just now" : fmtDur(s) + " ago";
        }
    };
    const localize = () => localizeIn(roots);
    // Runs of results with the same outcome in the panel's result table are collapsed into a summary row, which
    // expands them. A live update renders all rows again, so the runs are collapsed again after each, keeping the
    // runs that were expanded (by their oldest row, which stays the same while a run grows).
    const openRuns = new Set();
    const minRun = 3;
    const applyResultRuns = () => {
        const tbody = panelBody.querySelector(".results tbody");
        if (!tbody) return;
        for (const old of tbody.querySelectorAll(".run-summary")) old.remove();
        const rows = [...tbody.querySelectorAll("tr[data-outcome]")];
        let start = 0;
        while (start < rows.length) {
            // A run continues while no check changes its outcome: the results of several checks are interleaved,
            // so one failing and one passing check still make a single run.
            const outcomes = new Map();
            let end = start;
            while (end < rows.length) {
                const { checkName, outcome } = rows[end].dataset;
                if (outcomes.has(checkName) && outcomes.get(checkName) !== outcome) break;
                outcomes.set(checkName, outcome);
                end++;
            }
            const run = rows.slice(start, end);
            start = end;
            if (run.length < minRun) {
                for (const row of run) row.hidden = false;
                continue;
            }
            const key = run[run.length - 1].dataset.key;
            const open = openRuns.has(key);
            for (const row of run) row.hidden = !open;

            const summary = document.createElement("tr");
            summary.dataset.client = "";
            const failing = [...outcomes.values()].some((outcome) => outcome !== "ok");
            summary.className = "run-summary " + (failing ? "lvl-error" : "lvl-ok");
            const cell = document.createElement("td");
            cell.colSpan = 4;
            const button = document.createElement("button");
            button.type = "button";
            button.className = "run-toggle";
            button.dataset.run = key;
            button.setAttribute("aria-expanded", String(open));
            const marker = document.createElement("span");
            marker.className = "run-marker";
            marker.textContent = open ? "▾" : "▸";
            button.append(marker);

            // A part per check, in the order they appear: "Health v4 ✕ 20 × HTTP 404".
            for (const [check, outcome] of outcomes) {
                const own = run.filter((row) => row.dataset.checkName === check);
                const ok = outcome === "ok";
                const part = document.createElement("span");
                part.className = "run-part " + (ok ? "lvl-ok" : "lvl-error");
                const name = document.createElement("span");
                name.className = "run-check";
                name.textContent = check;
                const result = document.createElement("span");
                result.className = "run-result";
                result.textContent = ok ? "✓ " + own.length + " passed"
                    : "✕ " + own.length + " × " + own[0].querySelector(".result").textContent.trim().replace(/^✕\s*/, "");
                part.append(name, result);
                button.append(part);
            }

            const times = run.map((row) => new Date(row.querySelector("time").dateTime));
            const meta = document.createElement("span");
            meta.className = "run-meta";
            meta.textContent = fmtTime(times[times.length - 1]) + "–" + fmtTime(times[0]);
            button.append(meta);
            cell.append(button);
            summary.append(cell);
            run[0].before(summary);
        }
    };
    dash.addEventListener("click", (e) => {
        const toggle = e.target.closest(".run-toggle");
        if (!toggle) return;
        if (!openRuns.delete(toggle.dataset.run)) openRuns.add(toggle.dataset.run);
        applyResultRuns();
    });

    // The time axis of the large chart shows how long ago ("45m ago") or, toggled, clock times ("14:15"). The
    // labels are rendered as "ago" and carry their time, so they are switched after every update.
    let clockTimes = storage.get("flipper.chartTime") === "clock";
    const applyChartTime = () => {
        const toggle = panelBody.querySelector("[data-toggle-chart-time]");
        if (toggle) {
            toggle.setAttribute("aria-pressed", String(clockTimes));
            toggle.title = clockTimes ? "Show how long ago" : "Show clock times";
            toggle.setAttribute("aria-label", clockTimes
                ? "Show how long ago on the time axis" : "Show clock times on the time axis");
        }
        const labels = [...panelBody.querySelectorAll(".large-chart text[data-at]")];
        if (labels.length === 0) return;
        const times = labels.map((el) => new Date(el.dataset.at));
        // Over more than a day and a half, the day matters too.
        const long = times[times.length - 1] - times[0] > 36 * 3600 * 1000;
        labels.forEach((el, i) => {
            const d = times[i];
            el.textContent = !clockTimes ? el.dataset.agoLabel : long ? fmtDay(d) + " " + fmtHM(d) : fmtHM(d);
        });
    };
    dash.addEventListener("click", (e) => {
        if (!e.target.closest("[data-toggle-chart-time]")) return;
        clockTimes = !clockTimes;
        storage.set("flipper.chartTime", clockTimes ? "clock" : "ago");
        applyChartTime();
    });

    const levelOf = (el) => (/\blvl-(\w+)/.exec(el.getAttribute("class") || "") || [])[1] || "unknown";

    // Hovering a node in the graph highlights its lines and the nodes they connect it to. Live updates reset the
    // classes, so the highlight is applied again after each.
    let graphFocus = null; // {svg, node}: the hovered node's data-node, in its graph.
    const applyGraphFocus = () => {
        for (const svg of target.querySelectorAll("svg.graph")) {
            const node = graphFocus && graphFocus.svg === svg ? graphFocus.node : null;
            const lit = new Set(node ? [node] : []);
            for (const edge of svg.querySelectorAll(".g-edge[data-ends]")) {
                const ends = edge.dataset.ends.split(" ");
                const on = ends.includes(node);
                edge.classList.toggle("g-lit", on);
                if (on) ends.forEach((end) => lit.add(end));
            }
            for (const n of svg.querySelectorAll(".g-node[data-node]")) n.classList.toggle("g-lit", lit.has(n.dataset.node));
            svg.toggleAttribute("data-focus", lit.size > 0);
        }
    };
    const setGraphFocus = (el) => {
        const node = el && el.closest(".g-node[data-node]");
        const next = node ? { svg: node.closest("svg.graph"), node: node.dataset.node } : null;
        if (next?.svg === graphFocus?.svg && next?.node === graphFocus?.node) return;
        graphFocus = next;
        applyGraphFocus();
    };
    // Only for a mouse: a tap opens the panel, and would leave the highlight behind.
    dash.addEventListener("pointerover", (e) => { if (e.pointerType === "mouse") setGraphFocus(e.target); });
    dash.addEventListener("pointerout", (e) => { if (!e.relatedTarget) setGraphFocus(null); });
    dash.addEventListener("focusin", (e) => setGraphFocus(e.target));
    dash.addEventListener("focusout", (e) => { if (!dash.contains(e.relatedTarget)) setGraphFocus(null); });

    // Short-lived highlights of what changed in a live update: a class on the elements matching a selector, until
    // it expires. Live updates reset the classes, so they are added again after each; adding a class back in the
    // same task doesn't restart its animation.
    const marks = new Map(); // selector + " " + class -> {selector, cls, until}
    const applyMarks = () => {
        const now = Date.now();
        for (const [key, m] of marks) {
            const expired = m.until <= now;
            if (expired) marks.delete(key);
            for (const el of document.querySelectorAll(m.selector)) el.classList.toggle(m.cls, !expired);
        }
    };
    const mark = (selector, cls, ms) => {
        marks.set(selector + " " + cls, { selector, cls, until: Date.now() + ms });
        setTimeout(applyMarks, ms + 50);
    };
    // What a live update may change, to compare with after it.
    const snapshot = () => ({
        levels: new Map([...target.querySelectorAll("[data-status-key]")].map((el) => [el.dataset.statusKey, levelOf(el)])),
        events: new Set([...target.querySelectorAll(".event[data-key]")].map((el) => el.dataset.key)),
        stats: [...target.querySelectorAll(".stats strong")].map((el) => el.textContent),
    });
    const noticeChanges = (before) => {
        // A server that turns healthy or unhealthy glows, but not one that is checked for the first time.
        for (const el of target.querySelectorAll("[data-status-key]")) {
            const key = el.dataset.statusKey;
            const was = before.levels.get(key);
            const now = levelOf(el);
            if (was && was !== "unknown" && was !== now && (now === "ok" || now === "error")) {
                mark('[data-status-key="' + CSS.escape(key) + '"]', "glow", 1600);
            }
        }
        for (const el of target.querySelectorAll(".event[data-key]")) {
            if (!before.events.has(el.dataset.key)) mark('.event[data-key="' + CSS.escape(el.dataset.key) + '"]', "fresh", 3000);
        }
        target.querySelectorAll(".stats strong").forEach((el, i) => {
            if (before.stats[i] !== undefined && before.stats[i] !== el.textContent) {
                mark(".stats li:nth-child(" + (i + 1) + ") strong", "bump", 1600);
            }
        });
    };

    // The browser tab shows the overall status: the number of unhealthy servers in the title, and a colored dot
    // on the icon. The icon is the logo as an SVG data URI that turns white in dark mode; drawn on a canvas, it is
    // given the color of the current mode itself.
    const baseTitle = document.title;
    const icon = document.querySelector('link[rel="icon"]');
    const baseIcon = icon && icon.getAttribute("href");
    const darkMode = matchMedia("(prefers-color-scheme: dark)");
    const logos = {};
    const loadLogo = (fill) => (logos[fill] ||= new Promise((resolve, reject) => {
        const svg = decodeURIComponent(baseIcon.slice(baseIcon.indexOf(",") + 1))
            .replace(/<style>.*<\/style>/, "<style>path{fill:" + fill + "}</style>")
            .replace("<svg ", "<svg width='64' height='64' ");
        const img = new Image();
        img.onload = () => resolve(img);
        img.onerror = reject;
        img.src = "data:image/svg+xml," + encodeURIComponent(svg);
    }));
    let iconLevel = null;
    const drawIcon = async (level) => {
        const color = { ok: "--ok", warn: "--warn", error: "--error" }[level];
        if (!color || !baseIcon.startsWith("data:image/svg+xml,")) { icon.href = baseIcon; return; }
        try {
            const img = await loadLogo(darkMode.matches ? "#fff" : "#000");
            if (iconLevel !== level) return; // Changed again while loading.
            const size = 64;
            const canvas = document.createElement("canvas");
            canvas.width = canvas.height = size;
            const ctx = canvas.getContext("2d");
            ctx.drawImage(img, 0, 0, size, size);
            // The dot, with a ring cut out of the logo around it.
            ctx.globalCompositeOperation = "destination-out";
            ctx.beginPath();
            ctx.arc(size - 15, size - 15, 15, 0, 2 * Math.PI);
            ctx.fill();
            ctx.globalCompositeOperation = "source-over";
            ctx.beginPath();
            ctx.arc(size - 15, size - 15, 11, 0, 2 * Math.PI);
            ctx.fillStyle = getComputedStyle(document.documentElement).getPropertyValue(color).trim();
            ctx.fill();
            icon.href = canvas.toDataURL("image/png");
        } catch {
            icon.href = baseIcon;
        }
    };
    darkMode.addEventListener("change", () => { iconLevel = null; applyTabStatus(); });
    const applyTabStatus = () => {
        const overview = target.querySelector(".overview");
        if (!overview) return;
        const unhealthy = Number(overview.dataset.unhealthy) || 0;
        const title = unhealthy > 0 ? "(" + unhealthy + ") " + baseTitle : baseTitle;
        if (document.title !== title) document.title = title;
        const level = levelOf(overview);
        if (icon && level !== iconLevel) {
            iconLevel = level;
            drawIcon(level);
        }
    };

    const refresh = () => {
        roots.forEach(drawStrips); localize(); tick(); applyActivityTab(); applyPlanToggles(); applyResultRuns(); applyChartTime();
        applyGraphFocus(); applyMarks(); applyTabStatus(); applyActivityFilter(); applyGroupCollapse(); placeGraphCopies();
        applySimToggles();
    };
    refresh();
    setInterval(tick, 1000);

    // A check result pings the check's dot. Pings are drawn in an overlay in page coordinates, so they work the
    // same for dots in HTML and in SVG, and aren't clipped by the cards.
    const ping = (check) => {
        const scope = panel.hidden ? target : panelBody;
        for (const el of scope.querySelectorAll('[data-check="' + CSS.escape(check.key) + '"]')) {
            const r = el.getBoundingClientRect();
            if (!r.width) continue; // In the hidden view.
            const p = document.createElement("div");
            p.className = "ping " + (check.ok ? "ping-ok" : "ping-bad");
            p.style.left = r.left + r.width / 2 + window.scrollX + "px";
            p.style.top = r.top + r.height / 2 + window.scrollY + "px";
            const label = document.createElement("span");
            label.textContent = check.ok ? check.latency : "failed";
            p.append(label);
            pings.append(p);
            setTimeout(() => p.remove(), 1600);
        }
    };

    // Tooltips for past check results. Bubbles and bars are positional, so after a live update the element under
    // the pointer can stand for another result: the tooltip is refreshed from whatever is under the pointer.
    const tip = document.createElement("div");
    tip.className = "tip";
    tip.hidden = true;
    document.body.append(tip);
    let pointer = null;
    const tipLine = (cls, text) => {
        const el = document.createElement("div");
        el.className = cls;
        el.textContent = text;
        tip.append(el);
        return el;
    };

    // The results of a check are in the page once, as JSON; bars and bubbles carry their index. See ResultsData.
    const resultOf = (el) => {
        const host = el.closest("[data-results]");
        if (!host) return null;
        const root = el.closest("#panel-body") || target;
        const script = root.querySelector('script[data-results-for="' + CSS.escape(host.dataset.results) + '"]');
        if (!script) return null;
        const data = JSON.parse(script.textContent);
        const r = data.r[Number(el.dataset.i)];
        if (!r) return null;
        const [ms, ok, latency, code, state, rise, fall, error] = r;
        return { at: new Date(ms), ok, latency, code, state, rise, fall, error: error >= 0 ? data.e[error] : "",
            riseThreshold: data.rt, fallThreshold: data.ft };
    };
    // The points of a chart are in the page as JSON, and carry their index into them. See ChartPointsData.
    const bucketOf = (el) => {
        const host = el.closest("[data-points]");
        if (!host) return null;
        const root = el.closest("#panel-body") || target;
        const data = jsonIn(root, "data-points-for", host.dataset.points, new Map());
        const p = data?.p[Number(el.dataset.b)];
        if (!p) return null;
        const [start, count, failures, avg, max] = p;
        return { at: new Date(start * 1000), to: new Date((start + data.s) * 1000), count, failures, avg, max };
    };
    // How a result counts towards the check changing state; the same as sampleStreak in Go.
    const streakOf = (r) => {
        if (r.ok) {
            return r.state !== "healthy" && r.riseThreshold > 1
                ? "Pass " + r.rise + " of " + r.riseThreshold + " needed to turn healthy"
                : "Pass " + r.rise + " in a row";
        }
        return r.state !== "unhealthy" && r.fallThreshold > 1
            ? "Failure " + r.fall + " of " + r.fallThreshold + " before turning unhealthy"
            : "Failure " + r.fall + " in a row";
    };
    const showTip = (el) => {
        const d = el.dataset;
        // Chart points and hours of the uptime strip summarize many results; bars and bubbles are a single one.
        const bucket = "b" in d ? bucketOf(el) : null;
        const uptime = d.kind === "uptime";
        const result = bucket || uptime ? null : resultOf(el);
        if (!bucket && !uptime && !result) { hideTip(); return; }
        const at = result ? result.at : bucket ? bucket.at : new Date(d.at);
        const ago = Math.max(0, Math.round((Date.now() - at) / 1000));
        tip.replaceChildren();
        const name = el.closest("[data-tip-name]");
        if (name) tipLine("tip-name", name.dataset.tipName);
        if (d.kind === "uptime") {
            // An hour of the uptime strip.
            tip.dataset.ok = String(el.classList.contains("lvl-ok") || el.classList.contains("lvl-unknown"));
            tipLine("tip-time", fmtDay(at) + " " + fmtHM(at) + "–" + fmtHM(new Date(d.to)));
            tipLine("tip-result", d.title);
        } else if (bucket) {
            // A chart point: the results of a period of time.
            const { count, failures } = bucket;
            tip.dataset.ok = String(failures === 0);
            tipLine("tip-time", fmtHM(at) + "–" + fmtHM(bucket.to) + " · " + fmtDur(ago) + " ago");
            tipLine("tip-result", count + (count === 1 ? " result" : " results")
                + (failures ? ", " + failures + " failed" : ", all passed"));
            if (count > failures) tipLine("tip-streak", "Average " + bucket.avg + ", max " + bucket.max);
        } else {
            // A single result.
            tip.dataset.ok = String(result.ok);
            tipLine("tip-time", fmtTime(at) + " · " + (ago < 3 ? "just now" : fmtDur(ago) + " ago"));
            tipLine("tip-result", (result.ok ? "Passed" : "Failed") + (result.latency ? " in " + result.latency : "")
                + (result.code ? " · HTTP " + result.code : ""));
            if (result.error) tipLine("tip-error", result.error);
            tipLine("tip-streak", streakOf(result));
            if (result.state) tipLine("tip-state", "Check " + result.state + " after this result");
        }

        tip.hidden = false;
        const r = el.getBoundingClientRect();
        const t = tip.getBoundingClientRect();
        const left = Math.min(Math.max(8, r.left + r.width / 2 - t.width / 2), window.innerWidth - t.width - 8);
        const top = r.top - t.height - 8 >= 8 ? r.top - t.height - 8 : r.bottom + 8;
        tip.style.left = left + "px";
        tip.style.top = top + "px";
    };
    const hideTip = () => { tip.hidden = true; };
    dash.addEventListener("pointerover", (e) => {
        const el = e.target.closest("[data-tip]");
        if (el) showTip(el);
    });
    dash.addEventListener("pointerout", (e) => {
        if (!e.relatedTarget || !e.relatedTarget.closest || !e.relatedTarget.closest("[data-tip]")) hideTip();
    });
    document.addEventListener("pointermove", (e) => { pointer = [e.clientX, e.clientY]; }, { passive: true });
    window.addEventListener("scroll", hideTip, { passive: true });
    const refreshTip = () => {
        if (tip.hidden || !pointer) return;
        const under = document.elementFromPoint(pointer[0], pointer[1]);
        const el = under && under.closest("[data-tip]");
        if (el) showTip(el); else hideTip();
    };

    // Copy buttons. The clipboard API needs a secure context (https or localhost), so fall back to a selection.
    const copyText = async (text) => {
        try {
            await navigator.clipboard.writeText(text);
            return true;
        } catch {
            const area = document.createElement("textarea");
            area.value = text;
            area.setAttribute("readonly", "");
            area.style.position = "fixed";
            area.style.opacity = "0";
            document.body.append(area);
            area.select();
            const ok = document.execCommand("copy");
            area.remove();
            return ok;
        }
    };
    // Copy buttons in the graph and servers in the simulator's diagram are SVG, not buttons: Enter and Space press
    // them too.
    document.addEventListener("keydown", (e) => {
        if ((e.key !== "Enter" && e.key !== " ") || !e.target.matches
            || !e.target.matches('[data-copy][role="button"], g[data-sim-server][role="button"]')) return;
        e.preventDefault();
        e.stopPropagation();
        e.target.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    }, true);
    document.addEventListener("click", async (e) => {
        const button = e.target.closest("[data-copy]");
        if (!button) return;
        e.stopPropagation();
        const ok = await copyText(button.hasAttribute("data-copy-link") ? location.href : button.dataset.copy);
        // A live update resets the button's attributes, so the confirmation floats in the overlay.
        const r = button.getBoundingClientRect();
        const note = document.createElement("div");
        note.className = "copy-note" + (ok ? "" : " copy-note-failed");
        note.setAttribute("role", "status");
        note.textContent = ok ? "Copied" : "Copy failed";
        note.style.left = r.left + r.width / 2 + window.scrollX + "px";
        note.style.top = r.top + window.scrollY + "px";
        pings.append(note);
        setTimeout(() => note.remove(), 1300);
    }, true);

    // Detail panel of a server. Its content is fetched when it opens, and again on every live update.
    let openServer = null;
    let chartRange = storage.get("flipper.chartRange") || "15m";
    let opener = null;
    let loading = false;
    let reloadPanel = false;
    let panelRequest = null; // The AbortController of the request in flight.
    const panelTimeout = 10 * 1000;
    // Stops the request in flight, when what it loads is no longer wanted: the next load starts right away.
    const abortPanelLoad = () => { if (panelRequest) panelRequest.abort(); };
    // The chart draws in when the panel opens or its range changes. Restarting the animation needs a reflow.
    let drawChart = false;
    let drawTimer = 0;
    const drawIn = () => {
        panelBody.removeAttribute("data-draw-in");
        void panelBody.offsetWidth;
        panelBody.setAttribute("data-draw-in", "");
        clearTimeout(drawTimer);
        drawTimer = setTimeout(() => panelBody.removeAttribute("data-draw-in"), 800);
    };
    const loadPanel = async () => {
        if (!openServer) return;
        if (loading) { reloadPanel = true; return; }
        loading = true;
        const wanted = openServer;
        const range = chartRange;
        const request = new AbortController();
        panelRequest = request;
        const timeout = setTimeout(() => request.abort(), panelTimeout);
        try {
            const res = await fetch("/dashboard/server?group=" + encodeURIComponent(wanted.group)
                + "&server=" + encodeURIComponent(wanted.server) + "&range=" + encodeURIComponent(range),
            { cache: "no-store", signal: request.signal });
            const html = res.ok ? await res.text()
                : '<p class="muted">This server is no longer monitored.</p>';
            if (openServer === wanted) {
                morphInto(panelBody, html);
                // A reload that started before the range changed is not the chart that was asked for.
                if (range === chartRange) panelBody.removeAttribute("data-loading");
                if (drawChart && range === chartRange) {
                    drawChart = false;
                    drawIn();
                }
                refresh();
                refreshTip();
            }
        } catch {
            // Keep what is shown, the next live update tries again.
        } finally {
            clearTimeout(timeout);
            if (panelRequest === request) panelRequest = null;
            if (!reloadPanel) panelBody.removeAttribute("data-loading");
            loading = false;
            if (reloadPanel) { reloadPanel = false; loadPanel(); }
        }
    };
    // The open panel is in the URL (#server/<group>/<server>), so it can be shared and survives a reload.
    const panelHash = (s) => "#server/" + encodeURIComponent(s.group) + "/" + encodeURIComponent(s.server);
    const serverFromHash = () => {
        const m = /^#server\/([^/]+)\/([^/]+)$/.exec(location.hash);
        if (!m) return null;
        try {
            return { group: decodeURIComponent(m[1]), server: decodeURIComponent(m[2]) };
        } catch {
            return null;
        }
    };
    // openPanel opens the panel of a server ({group, server}). el is the element that opened it, if any, which
    // gets the focus back when the panel closes.
    const openPanel = (server, el, stepping) => {
        if (openServer && openServer.group === server.group && openServer.server === server.server) return;
        openServer = server;
        if (!stepping) opener = el || null;
        if (location.hash !== panelHash(server)) history.replaceState(null, "", panelHash(server));
        // Stepping to another server keeps the current content until the next one is loaded.
        if (!stepping) panelBody.innerHTML = '<p class="muted">Loading…</p>';
        abortPanelLoad();
        drawChart = true;
        panel.hidden = false;
        document.body.classList.add("panel-open");
        panel.querySelector(".panel-close").focus();
        loadPanel();
    };
    const closePanel = () => {
        if (!openServer) return;
        openServer = null;
        abortPanelLoad();
        panel.hidden = true;
        document.body.classList.remove("panel-open");
        if (location.hash) history.replaceState(null, "", location.pathname + location.search);
        hideTip();
        if (opener && opener.isConnected) opener.focus();
    };
    // The servers in the order of the page, to step through them in the panel.
    const serverOrder = () => {
        const seen = new Set();
        const order = [];
        for (const el of target.querySelectorAll("[data-open-server][data-group][data-server]")) {
            const key = el.dataset.group + "/" + el.dataset.server;
            if (seen.has(key)) continue;
            seen.add(key);
            order.push({ group: el.dataset.group, server: el.dataset.server });
        }
        return order;
    };
    const stepPanel = (step) => {
        if (!openServer) return;
        const order = serverOrder();
        if (order.length < 2) return;
        const i = order.findIndex((s) => s.group === openServer.group && s.server === openServer.server);
        // A server that is no longer on the page steps to the first or last.
        const next = order[i < 0 ? (step > 0 ? 0 : order.length - 1) : (i + step + order.length) % order.length];
        openPanel(next, null, true);
    };
    dash.addEventListener("click", (e) => {
        const step = e.target.closest("[data-panel-step]");
        if (step) { stepPanel(Number(step.dataset.panelStep)); return; }
        if (e.target.closest("[data-close-panel]")) { closePanel(); return; }
        const range = e.target.closest("[data-chart-range]");
        if (range) {
            if (range.dataset.chartRange !== chartRange) {
                drawChart = true;
                panelBody.setAttribute("data-loading", "");
            }
            chartRange = range.dataset.chartRange;
            storage.set("flipper.chartRange", chartRange);
            abortPanelLoad();
            loadPanel();
            return;
        }
        const el = e.target.closest("[data-open-server]");
        if (el && !e.target.closest("a")) openPanel({ group: el.dataset.group, server: el.dataset.server }, el);
    });
    document.addEventListener("keydown", (e) => {
        if (e.key === "Escape") { closePanel(); return; }
        if (openServer && (e.key === "ArrowLeft" || e.key === "ArrowRight") && !e.altKey && !e.ctrlKey && !e.metaKey
            && !(e.target.closest && e.target.closest("input, select, textarea, [role=tab]"))) {
            e.preventDefault();
            stepPanel(e.key === "ArrowLeft" ? -1 : 1);
            return;
        }
        const el = e.target.closest && !e.target.closest("a") && e.target.closest('[data-open-server][role="button"]');
        if (el && (e.key === "Enter" || e.key === " ")) {
            e.preventDefault();
            openPanel({ group: el.dataset.group, server: el.dataset.server }, el);
        }
    });

    onTimeZoneChange = () => {
        refresh();
        refreshTip();
    };

    // Open the panel of a link, and follow changes to the address.
    const followHash = () => {
        const server = serverFromHash();
        if (server) openPanel(server);
        else closePanel();
    };
    window.addEventListener("hashchange", followHash);
    if (serverFromHash()) followHash();

    if (!("EventSource" in window)) {
        setLive("off", "Live updates unavailable");
        return;
    }
    // When the stream is gone for a while, the page says the data may be out of date. The server pings every 15
    // seconds, so a stream that stays quiet much longer died without an error: it is opened again.
    const staleAfter = 10 * 1000;
    const silentAfter = 40 * 1000;
    const stale = document.getElementById("stale");
    let lastHeard = Date.now();
    let es = null;
    const heard = () => {
        lastHeard = Date.now();
        setLive("on", "Live");
    };
    const checkStale = () => {
        const silent = Date.now() - lastHeard;
        const isStale = es && (es.readyState !== EventSource.OPEN ? silent > staleAfter : silent > silentAfter);
        dash.toggleAttribute("data-stale", Boolean(isStale));
        stale.hidden = !isStale;
        if (isStale) {
            const since = new Date(lastHeard);
            stale.textContent = "Lost the connection to Flipper " + fmtDur(Math.round(silent / 1000)) + " ago. "
                + "Showing what it reported at " + fmtTime(since) + ", reconnecting…";
        }
        // A stream that went quiet is opened again. The browser stops retrying one whose response wasn't a stream
        // (e.g. a proxy's error page while Flipper restarts), so that one is opened again too, every few seconds.
        if (es && es.readyState === EventSource.OPEN && silent > silentAfter) connect();
        if (es && es.readyState === EventSource.CLOSED && Date.now() - lastConnect > retryAfter) connect();
    };
    const retryAfter = 5 * 1000;
    let lastConnect = 0;
    const connect = () => {
        lastConnect = Date.now();
        if (es) es.close();
        es = new EventSource("/v1/state/stream?view=" + encodeURIComponent(dash.dataset.mode));
        es.addEventListener("open", heard);
        es.addEventListener("error", () => setLive("off", "Reconnecting…"));
        es.addEventListener("ping", heard);
        es.addEventListener("update", onUpdate);
        es.addEventListener("check", onCheck);
    };
    reconnect = connect;
    setInterval(checkStale, 1000);
    const onUpdate = (e) => {
        heard();
        const before = snapshot();
        morphInto(target, e.data);
        noticeChanges(before);
        refresh();
        refreshTip();
        loadPanel();
        for (const groupID of [...sims.keys()]) loadSim(groupID);
        checkStale();
    };
    const onCheck = (e) => {
        heard();
        if (document.hidden) return;
        try { ping(JSON.parse(e.data)); } catch { /* Ignore malformed events. */ }
    };
    connect();
})();
