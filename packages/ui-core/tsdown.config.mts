import { defineConfig } from 'tsdown'

// Declarations only (dist/index.d.ts); tsup builds the JavaScript and CSS.
export default defineConfig({
  entry: ['src/index.ts'],
  // One format: a `cjs` pass would also write dist/index.js over tsup's.
  format: 'esm',
  dts: { dtsOnly: true, sourcemap: false },
  outExtensions: () => ({ dts: '.d.ts' }),
  deps: { neverBundle: [/\.css$/] },
  // Keep what build:css and build:js already wrote.
  clean: false
})
