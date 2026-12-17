import {themes as prismThemes} from 'prism-react-renderer';
import type {Config} from '@docusaurus/types';
import type * as Preset from '@docusaurus/preset-classic';
import fs from 'node:fs';
import path from 'node:path';

// Docs for the hugr platform and its node (spec 029). The same look as the duckdb-acl, tresor and acl-otel sites and
// the org site (hugr-lab.github.io); published by this repo's pages.yml to https://hugr-lab.github.io/hugr-platform/.
// The node's pages (docs/node/) are not in this repository: scripts/docs/node_docs.sh fetches them from the hugr-node
// release the umbrella chart pins.

const site = {
  url: 'https://hugr-lab.github.io',
  baseUrl: '/hugr-platform/',
  home: 'https://hugr-lab.github.io/',
  impressum: 'https://hugr-lab.github.io/impressum/',
  datenschutz: 'https://hugr-lab.github.io/datenschutz/',
};

// A version per platform release (spec 029): pages.yml snapshots each release tag's docs at build time, so
// versions.json is generated, newest first. Only the latest release is indexed: Next and older releases carry noIndex.
// Without a release that has docs, the current docs are the one version and stay indexed.
const versionsFile = path.join(__dirname, 'versions.json');
const released: string[] = fs.existsSync(versionsFile) ? JSON.parse(fs.readFileSync(versionsFile, 'utf8')) : [];
const noIndexVersions = Object.fromEntries(
  released.length ? ['current', ...released.slice(1)].map((v) => [v, {noIndex: true}]) : [],
);

const config: Config = {
  title: 'hugr platform',
  tagline: 'DuckDB nodes under access control, run on Kubernetes - the operator, the front, the console, tresor.',
  favicon: 'img/favicon.ico',

  url: site.url,
  baseUrl: site.baseUrl,
  baseUrlIssueBanner: false,
  trailingSlash: true,

  organizationName: 'hugr-lab',
  projectName: 'hugr-platform',

  // 'throw', not 'warn': docs-build.yml is the PR gate for website/ and the node's pages
  onBrokenLinks: 'throw',
  onBrokenAnchors: 'throw',

  i18n: {
    defaultLocale: 'en',
    locales: ['en'],
  },

  presets: [
    [
      'classic',
      {
        docs: {
          sidebarPath: './sidebars.ts',
          // Docs ARE the site: /hugr-platform/<page>/
          routeBasePath: '/',
          // the node's pages name hugr-node's file in their own front matter (custom_edit_url)
          editUrl: 'https://github.com/hugr-lab/hugr-platform/tree/main/website/',
          showLastUpdateTime: true,
          versions: noIndexVersions,
        },
        blog: false,
        theme: {
          customCss: './src/css/custom.css',
        },
      } satisfies Preset.Options,
    ],
  ],

  themes: ['@docusaurus/theme-mermaid'],

  markdown: {
    // plain Markdown full of `<placeholder>` and `{...}`: .md is CommonMark, never MDX
    format: 'detect',
    mermaid: true,
    hooks: {
      onBrokenMarkdownLinks: 'throw',
    },
  },

  themeConfig: {
    metadata: [
      {name: 'keywords', content: 'DuckDB, Kubernetes, operator, access control, data platform, dbt, Flight SQL, quack, OIDC'},
      {name: 'description', content: 'The hugr platform: DuckDB nodes under duckdb-acl, run on Kubernetes by an operator, reached through one front, administered from a console, with secrets in tresor.'},
    ],
    navbar: {
      title: 'hugr platform',
      logo: {
        alt: 'Hugr Lab',
        src: 'img/logo-circle.svg',
        href: '/',
      },
      items: [
        {
          type: 'docSidebar',
          sidebarId: 'docsSidebar',
          position: 'left',
          label: 'Docs',
        },
        ...(released.length ? [{type: 'docsVersionDropdown' as const, position: 'left' as const}] : []),
        {
          href: site.home,
          label: 'Hugr Lab',
          position: 'right',
        },
        {
          href: 'https://github.com/hugr-lab/hugr-platform',
          label: 'GitHub',
          position: 'right',
        },
      ],
    },
    colorMode: {
      defaultMode: 'light',
      disableSwitch: true,
      respectPrefersColorScheme: false,
    },
    footer: {
      style: 'dark',
      links: [
        {
          title: 'Docs',
          items: [
            {label: 'Concepts', to: '/concepts/'},
            {label: 'Install', to: '/install/requirements/'},
            {label: 'Connecting', to: '/connect/front/'},
            {label: 'ETL with dbt', to: '/etl/dbt/'},
          ],
        },
        {
          title: 'The parts',
          items: [
            {label: 'duckdb-acl', href: 'https://hugr-lab.github.io/duckdb-acl/'},
            {label: 'tresor-server', href: 'https://hugr-lab.github.io/tresor-server/'},
            {label: 'acl-otel (OpenTelemetry)', href: 'https://hugr-lab.github.io/acl-otel/'},
            {label: 'hugr-node on GitHub', href: 'https://github.com/hugr-lab/hugr-node'},
          ],
        },
        {
          title: 'Hugr Lab',
          items: [
            {label: 'Main site', href: site.home},
            {label: 'GitHub', href: 'https://github.com/hugr-lab/hugr-platform'},
            {label: 'Issues', href: 'https://github.com/hugr-lab/hugr-platform/issues'},
          ],
        },
        {
          title: 'Legal',
          items: [
            {label: 'Impressum', href: site.impressum},
            {label: 'Datenschutz', href: site.datenschutz},
          ],
        },
      ],
      copyright: `Copyright © ${new Date().getFullYear()} Hugr Lab.`,
    },
    prism: {
      theme: prismThemes.github,
      additionalLanguages: ['bash', 'sql', 'yaml', 'python', 'java', 'json'],
    },
  } satisfies Preset.ThemeConfig,
};

export default config;
