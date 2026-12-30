import { defineConfig } from "vite";
import { svelte } from "@sveltejs/vite-plugin-svelte";
import { cpSync } from "node:fs";

// PDFs need pdf.js's own files beside the page: decoders for scans (JBIG2, JPEG 2000), the standard fonts for PDFs
// that don't carry theirs, and character maps for Asian text. Copied in as they come, fetched only when a PDF asks.
const pdfFiles = {
  name: "pdf-files",
  writeBundle(options) {
    for (const d of ["wasm", "standard_fonts", "cmaps", "iccs"]) cpSync(`node_modules/pdfjs-dist/${d}`, `${options.dir}/pdfjs/${d}`, { recursive: true });
  },
};

export default defineConfig({
  base: "./",
  plugins: [svelte(), pdfFiles],
  build: { outDir: "../../backend/web", emptyOutDir: true, assetsInlineLimit: 0, cssCodeSplit: false, target: "es2022" },
});
