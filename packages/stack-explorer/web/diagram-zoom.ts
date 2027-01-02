export function wireDiagramZoom(
  canvas: HTMLElement,
  zoomOut: HTMLButtonElement,
  zoomIn: HTMLButtonElement,
  phone: MediaQueryList
) {
  const levels = [0.4, 0.6, 0.8, 1, 1.25, 1.5, 2];
  let level = 3;
  function setZoom(next: number) {
    if (next < 0 || next >= levels.length) return;
    const ratio = levels[next] / levels[level];
    const left = (canvas.scrollLeft + canvas.clientWidth / 2) * ratio - canvas.clientWidth / 2;
    const top = (canvas.scrollTop + canvas.clientHeight / 2) * ratio - canvas.clientHeight / 2;
    level = next;
    canvas.style.setProperty("--diagram-zoom", String(levels[level]));
    canvas.scrollTo(left, top);
    zoomOut.disabled = level === 0;
    zoomIn.disabled = level === levels.length - 1;
  }

  const phoneMaximum = 4;
  const phoneStep = 1.5;
  let scale = 1;
  let pinchDistance = 0;

  function zoomPhone(next: number, x: number, y: number) {
    const zoom = Math.max(1, Math.min(phoneMaximum, next));
    const ratio = zoom / scale;
    const left = (canvas.scrollLeft + x) * ratio - x;
    const top = (canvas.scrollTop + y) * ratio - y;
    scale = zoom;
    canvas.style.setProperty("--diagram-zoom", String(scale));
    canvas.scrollTo(left, top);
    zoomOut.disabled = scale <= 1;
    zoomIn.disabled = scale >= phoneMaximum;
  }

  zoomOut.onclick = () => {
    if (phone.matches)
      zoomPhone(scale / phoneStep, canvas.clientWidth / 2, canvas.clientHeight / 2);
    else setZoom(level - 1);
  };
  zoomIn.onclick = () => {
    if (phone.matches)
      zoomPhone(scale * phoneStep, canvas.clientWidth / 2, canvas.clientHeight / 2);
    else setZoom(level + 1);
  };
  canvas.addEventListener(
    "touchstart",
    (event) => {
      if (!phone.matches || event.touches.length !== 2) return;
      const [first, second] = Array.from(event.touches);
      pinchDistance = Math.hypot(first.clientX - second.clientX, first.clientY - second.clientY);
    },
    { passive: true }
  );
  function movePinch(event: TouchEvent) {
    if (!pinchDistance || event.touches.length !== 2) return;
    if (event.cancelable) event.preventDefault();
    const first = event.touches[0];
    const second = event.touches[1];
    const distance = Math.hypot(first.clientX - second.clientX, first.clientY - second.clientY);
    if (distance <= 0) return;
    const bounds = canvas.getBoundingClientRect();
    zoomPhone(
      (scale * distance) / pinchDistance,
      (first.clientX + second.clientX) / 2 - bounds.left,
      (first.clientY + second.clientY) / 2 - bounds.top
    );
    pinchDistance = distance;
  }
  const stopPinch = () => {
    pinchDistance = 0;
  };
  canvas.addEventListener("touchend", stopPinch, { passive: true });
  canvas.addEventListener("touchcancel", stopPinch, { passive: true });
  if (phone.matches) canvas.addEventListener("touchmove", movePinch, { passive: false });
  phone.addEventListener("change", ({ matches }) => {
    if (matches) {
      canvas.addEventListener("touchmove", movePinch, { passive: false });
      return;
    }
    canvas.removeEventListener("touchmove", movePinch);
    stopPinch();
    canvas.style.setProperty("--diagram-zoom", String(levels[level]));
    zoomOut.disabled = level === 0;
    zoomIn.disabled = level === levels.length - 1;
  });

  return () => {
    zoomPhone(1, 0, 0);
    canvas.scrollTo(0, 0);
  };
}
