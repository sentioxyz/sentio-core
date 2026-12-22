import { defineConfig } from 'oxlint'

const banTsComment = [
  'error',
  {
    'ts-ignore': 'allow-with-description',
    'ts-expect-error': 'allow-with-description'
  }
] as const

/** ESLint's `js.configs.recommended`, minus what TypeScript reports itself. */
const jsRecommended = {
  'for-direction': 'error',
  'no-async-promise-executor': 'error',
  'no-case-declarations': 'error',
  'no-compare-neg-zero': 'error',
  'no-cond-assign': 'error',
  'no-constant-binary-expression': 'error',
  'no-constant-condition': 'error',
  'no-control-regex': 'error',
  'no-debugger': 'error',
  'no-delete-var': 'error',
  'no-dupe-else-if': 'error',
  'no-duplicate-case': 'error',
  'no-empty': 'error',
  'no-empty-character-class': 'error',
  'no-empty-pattern': 'error',
  'no-empty-static-block': 'error',
  'no-ex-assign': 'error',
  'no-extra-boolean-cast': 'error',
  'no-fallthrough': 'error',
  'no-global-assign': 'error',
  'no-invalid-regexp': 'error',
  'no-irregular-whitespace': 'error',
  'no-loss-of-precision': 'error',
  'no-misleading-character-class': 'error',
  'no-nonoctal-decimal-escape': 'error',
  'no-prototype-builtins': 'error',
  'no-regex-spaces': 'error',
  'no-self-assign': 'error',
  'no-shadow-restricted-names': 'error',
  'no-sparse-arrays': 'error',
  'no-unsafe-finally': 'error',
  'no-unsafe-optional-chaining': 'error',
  'no-unused-labels': 'error',
  'no-unused-private-class-members': 'error',
  'no-useless-backreference': 'error',
  'no-useless-catch': 'error',
  'no-useless-escape': 'error',
  'require-yield': 'error',
  'use-isnan': 'error',
  'valid-typeof': 'error'
} as const

const reactRecommended = {
  'react/display-name': 'error',
  'react/jsx-no-comment-textnodes': 'error',
  'react/jsx-no-duplicate-props': 'error',
  'react/jsx-no-target-blank': 'error',
  'react/jsx-no-undef': 'error',
  'react/no-children-prop': 'error',
  'react/no-danger-with-children': 'error',
  'react/no-direct-mutation-state': 'error',
  'react/no-find-dom-node': 'error',
  'react/no-is-mounted': 'error',
  'react/no-render-return-value': 'error',
  'react/no-string-refs': 'error',
  'react/no-unescaped-entities': 'error',
  'react/no-unknown-property': 'error',
  'react/require-render-return': 'error',
  'react/rules-of-hooks': 'error'
} as const

export default defineConfig({
  plugins: ['typescript', 'import', 'react'],
  categories: { correctness: 'off' },
  ignorePatterns: [
    '**/dist/**',
    '**/testdata/**',
    '**/out/**',
    '**/gen/**',
    '**/.*/**',
    '**/next-env.d.ts',
    'packages/browser-extension/**/inject.js',
    'packages/{chain,scip}/**/*.test.ts'
  ],
  rules: {
    'no-array-constructor': 'error',
    'typescript/ban-ts-comment': banTsComment,
    'typescript/no-duplicate-enum-values': 'error',
    'typescript/no-extra-non-null-assertion': 'error',
    'typescript/no-misused-new': 'error',
    'typescript/no-namespace': 'error',
    'typescript/no-unnecessary-type-constraint': 'error',
    'typescript/no-unsafe-declaration-merging': 'error',
    'typescript/no-wrapper-object-types': 'error',
    'typescript/prefer-as-const': 'error',
    'typescript/prefer-namespace-keyword': 'error'
  },
  overrides: [
    {
      files: ['**/*.{ts,tsx,mts,cts}'],
      rules: {
        'prefer-const': 'error',
        'prefer-rest-params': 'error',
        'prefer-spread': 'error'
      }
    },
    {
      files: ['packages/{chain,scip}/**'],
      rules: {
        'no-unused-expressions': 'error',
        'no-unused-vars': [
          'error',
          {
            args: 'none',
            caughtErrors: 'none',
            varsIgnorePattern: '^_',
            ignoreRestSiblings: true,
            fix: { imports: 'safe-fix', variables: 'off' }
          }
        ],
        'no-var': 'error',
        'import/no-duplicates': 'warn',
        'typescript/no-empty-object-type': 'error',
        'typescript/no-non-null-asserted-optional-chain': 'error',
        'typescript/no-require-imports': 'error',
        'typescript/no-unsafe-function-type': 'error',
        'typescript/triple-slash-reference': 'error'
      }
    },
    {
      files: ['packages/browser-extension/**'],
      rules: {
        ...jsRecommended,
        ...reactRecommended,
        'no-var': 'error',
        'typescript/no-empty-object-type': 'error',
        'typescript/no-non-null-asserted-optional-chain': 'error',
        'typescript/no-this-alias': 'error',
        'typescript/no-unsafe-function-type': 'error',
        'typescript/triple-slash-reference': 'error'
      }
    },
    {
      files: ['packages/remix-plugin/**'],
      rules: {
        'no-unused-expressions': 'error',
        'typescript/no-this-alias': 'error'
      }
    }
  ]
})
