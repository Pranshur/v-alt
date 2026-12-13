import { defineConfig } from "vite";
import { svelte } from "@sveltejs/vite-plugin-svelte";

export default defineConfig({
  base: "./",
  plugins: [svelte()],
  build: { outDir: "../../backend/web", emptyOutDir: true, assetsInlineLimit: 0, cssCodeSplit: false, target: "es2022" },
});
