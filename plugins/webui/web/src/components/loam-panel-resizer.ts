// The left edge of a side panel; dragging it resizes the panel.
import { css, LitElement } from "lit";
import { customElement } from "lit/decorators.js";
import { panel } from "../store.ts";

@customElement("loam-panel-resizer")
export class LoamPanelResizer extends LitElement {
  static override styles = css`
    :host {
      position: absolute;
      left: -3px;
      top: 0;
      bottom: 0;
      width: 6px;
      cursor: col-resize;
      z-index: 1;
      touch-action: none;
    }
    :host(:hover) {
      background: var(--accent);
      opacity: 0.5;
    }
  `;

  #resizing = false;

  constructor() {
    super();
    this.addEventListener("pointerdown", (e) => {
      this.#resizing = true;
      this.setPointerCapture(e.pointerId);
    });
    this.addEventListener("pointermove", (e) => {
      if (this.#resizing) panel.resizeTo(e.clientX);
    });
    const end = (e: PointerEvent) => {
      if (!this.#resizing) return;
      this.#resizing = false;
      this.releasePointerCapture(e.pointerId);
      panel.saveWidth();
    };
    this.addEventListener("pointerup", end);
    this.addEventListener("pointercancel", end);
  }
}

declare global {
  interface HTMLElementTagNameMap {
    "loam-panel-resizer": LoamPanelResizer;
  }
}
