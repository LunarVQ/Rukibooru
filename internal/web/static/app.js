(() => {
  // Keep search input synchronized when clicking sidebar tags or clearing filters.
  document.addEventListener("click", (e) => {
    const tagBtn = e.target.closest("[data-tag-query]");
    if (tagBtn) {
      const input = document.getElementById("tag-search-input");
      if (input) {
        input.value = tagBtn.getAttribute("data-tag-query") || "";
      }
      document.querySelectorAll(".tag-btn.is-active").forEach((el) => {
        el.classList.remove("is-active");
      });
      if (tagBtn.classList.contains("tag-btn")) {
        tagBtn.classList.add("is-active");
      }
    }

    // Fit-to-screen <-> 1:1 full-size zoom toggle on post detail page.
    const zoomTrigger = e.target.closest("[data-zoom-toggle]");
    if (zoomTrigger) {
      const media = document.getElementById("post-full-media");
      const status = document.getElementById("zoom-status");
      if (media) {
        const zoomed = media.classList.toggle("is-zoomed");
        if (status) {
          status.textContent = zoomed
            ? "Showing 1:1 original size (click image to fit)"
            : "Fit to screen (click image for 1:1 original size)";
        }
      }
    }
  });
})();
