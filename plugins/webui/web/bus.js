// A minimal event bus for requests one region of the page makes of another,
// so regions do not have to know each other.
const target = new EventTarget();

export function emit(name, detail) {
  target.dispatchEvent(new CustomEvent(name, { detail }));
}

export function on(name, fn) {
  target.addEventListener(name, (e) => fn(e.detail));
}
