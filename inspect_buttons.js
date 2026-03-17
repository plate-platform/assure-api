
(function() {
  const result = [];
  document.querySelectorAll("button, [role=\"button\"]").forEach(b => {
    result.push({
      text: b.innerText,
      id: b.id,
      classes: b.className,
      aria: b.getAttribute("aria-label"),
      rect: b.getBoundingClientRect()
    });
  });
  return JSON.stringify(result);
})()

