import { Link } from '@tanstack/react-router'
import { ArrowUpRight } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { PublicLayout } from '@/components/layout'
import { Button } from '@/components/ui/button'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { useApiInfo } from '@/features/dashboard/hooks/use-status-data'
import { toIntlLocale } from '@/i18n/languages'

function CodeExample({ label, code }: { label: string; code: string }) {
  const { t } = useTranslation()
  return (
    <div className='bg-muted/35 overflow-hidden rounded-xl border'>
      <div className='text-muted-foreground flex items-center justify-between border-b px-4 py-1.5 text-xs'>
        <span>{label}</span>
        <CopyButton
          value={code}
          aria-label={t('Copy code')}
          tooltip={t('Copy code')}
          successTooltip={t('Copied')}
        />
      </div>
      <pre className='overflow-x-auto px-4 py-4 font-mono text-xs leading-6 sm:text-sm'>
        <code>{code}</code>
      </pre>
    </div>
  )
}

export function ApiDocs() {
  const { t, i18n } = useTranslation()
  const { baseUrl } = useApiInfo()
  // Keep user-configurable deployment URLs literal in copied shell commands.
  const apiOrigin = new URL(baseUrl).href
    .replace(/\/+$/, '')
    .replaceAll("'", '%27')
  const openAiBase = `${apiOrigin}/v1`

  const protocols = [
    {
      id: 'chat',
      tab: 'Chat',
      name: 'OpenAI Chat Completions',
      base: openAiBase,
      path: '/v1/chat/completions',
      header: 'Authorization: Bearer $JACKEY_API_KEY',
      body: {
        model: 'YOUR_MODEL_ID',
        messages: [{ role: 'user', content: 'Hello!' }],
      },
      result: 'choices[0].message.content',
    },
    {
      id: 'responses',
      tab: 'Responses',
      name: 'OpenAI Responses',
      base: openAiBase,
      path: '/v1/responses',
      header: 'Authorization: Bearer $JACKEY_API_KEY',
      body: { model: 'YOUR_MODEL_ID', input: 'Hello!' },
      result: t('output or response.output_text in the OpenAI SDK'),
    },
    {
      id: 'claude',
      tab: 'Claude',
      name: 'Claude Messages',
      base: apiOrigin,
      path: '/v1/messages',
      header: 'x-api-key: $JACKEY_API_KEY',
      version: 'anthropic-version: 2023-06-01',
      body: {
        model: 'YOUR_MODEL_ID',
        max_tokens: 128,
        messages: [{ role: 'user', content: 'Hello!' }],
      },
      result: t('text blocks in content'),
    },
    {
      id: 'gemini',
      tab: 'Gemini',
      name: 'Gemini GenerateContent',
      base: apiOrigin,
      path: '/v1beta/models/YOUR_MODEL_ID:generateContent',
      header: 'x-goog-api-key: $JACKEY_API_KEY',
      body: { contents: [{ role: 'user', parts: [{ text: 'Hello!' }] }] },
      result: 'candidates[0].content.parts',
    },
  ] as const

  const sections = [
    { id: 'endpoints', label: t('Endpoints') },
    { id: 'first-request', label: t('Send your first request') },
    { id: 'sdk', label: t('SDK setup') },
    { id: 'errors', label: t('Common errors') },
  ]

  const sdkExample = `import os
from openai import OpenAI

client = OpenAI(
    base_url=${JSON.stringify(openAiBase)},
    api_key=os.environ["JACKEY_API_KEY"],
)
response = client.chat.completions.create(
    model="YOUR_MODEL_ID",
    messages=[{"role": "user", "content": "Hello!"}],
)
print(response.choices[0].message.content)`

  function curlExample(protocol: (typeof protocols)[number]) {
    return [
      `curl -sS '${apiOrigin}${protocol.path}'`,
      `  -H "${protocol.header}"`,
      'version' in protocol ? `  -H "${protocol.version}"` : '',
      '  -H "Content-Type: application/json"',
      `  -d '${JSON.stringify(protocol.body, null, 2)}'`,
    ]
      .filter(Boolean)
      .join(' \\\n')
  }

  return (
    <PublicLayout>
      <div
        lang={toIntlLocale(i18n.resolvedLanguage || i18n.language)}
        className='mx-auto grid max-w-6xl gap-9 px-1 py-8 sm:px-4 lg:grid-cols-[11rem_minmax(0,1fr)] lg:gap-12 lg:py-14'
      >
        <aside className='lg:border-border/60 lg:border-r'>
          <nav
            aria-label={t('On this page')}
            className='flex flex-wrap gap-x-4 gap-y-3 text-sm lg:sticky lg:top-24 lg:flex-col lg:items-start'
          >
            {sections.map((section) => (
              <a
                key={section.id}
                href={`#${section.id}`}
                className='text-muted-foreground hover:text-foreground transition-colors'
              >
                {section.label}
              </a>
            ))}
          </nav>
        </aside>

        <article className='min-w-0 space-y-12 pb-10'>
          <section id='endpoints' className='scroll-mt-24 space-y-5'>
            <div className='space-y-3'>
              <h1 className='text-3xl font-semibold tracking-tight sm:text-4xl'>
                {t('JacKey API guide')}
              </h1>
              <p className='text-muted-foreground text-sm leading-relaxed'>
                {t(
                  'Choose a protocol, copy its base URL and enter your JacKey API key and model ID.'
                )}
              </p>
            </div>
            <div className='divide-y overflow-hidden rounded-xl border'>
              <div className='bg-muted/30 text-muted-foreground hidden gap-4 px-4 py-2 text-xs font-medium sm:grid sm:grid-cols-[minmax(0,1fr)_minmax(0,1.4fr)]'>
                <span>{t('Protocol and request path')}</span>
                <span>SDK Base URL</span>
              </div>
              {protocols.map((protocol) => (
                <div
                  key={protocol.id}
                  className='grid gap-2 px-4 py-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,1.4fr)] sm:items-center sm:gap-4'
                >
                  <div className='min-w-0'>
                    <h2 className='text-sm font-semibold'>{protocol.name}</h2>
                    <code className='text-muted-foreground text-xs break-all'>
                      POST {protocol.path.replace('YOUR_MODEL_ID', '{model}')}
                    </code>
                  </div>
                  <div className='bg-muted/50 flex min-w-0 items-center justify-between gap-2 rounded-md pl-3'>
                    <code className='text-xs break-all text-teal-800 dark:text-teal-300'>
                      {protocol.base}
                    </code>
                    <CopyButton
                      value={protocol.base}
                      aria-label={`${t('Copy base URL')} · ${protocol.name}`}
                      tooltip={t('Copy base URL')}
                      successTooltip={t('Copied')}
                    />
                  </div>
                </div>
              ))}
            </div>
          </section>

          <section id='first-request' className='scroll-mt-24 space-y-4'>
            <h2 className='text-xl font-semibold'>
              {t('Send your first request')}
            </h2>
            <ol className='text-muted-foreground list-decimal space-y-2 pl-5 text-sm leading-relaxed'>
              <li>
                <Link
                  className='text-foreground underline underline-offset-4'
                  to='/keys'
                >
                  {t('Create API Key')}
                </Link>{' '}
                <code>export JACKEY_API_KEY='YOUR_API_KEY'</code>
              </li>
              <li>
                <Link
                  className='text-foreground underline underline-offset-4'
                  to='/pricing'
                >
                  {t('Models')}
                </Link>{' '}
                {t(
                  'Replace YOUR_MODEL_ID with an available model that supports this protocol.'
                )}
              </li>
              <li>
                {t('Select the protocol and run its command in your terminal.')}
              </li>
            </ol>
            <Tabs defaultValue='chat'>
              <TabsList
                aria-label={t('Request protocol')}
                className='max-w-full'
              >
                {protocols.map((protocol) => (
                  <TabsTrigger key={protocol.id} value={protocol.id}>
                    {protocol.tab}
                  </TabsTrigger>
                ))}
              </TabsList>
              {protocols.map((protocol) => (
                <TabsContent
                  key={protocol.id}
                  value={protocol.id}
                  className='min-w-0 space-y-2'
                >
                  <CodeExample label='cURL' code={curlExample(protocol)} />
                  <p className='text-muted-foreground text-sm'>
                    {t('Output')} <code>{protocol.result}</code>
                  </p>
                </TabsContent>
              ))}
            </Tabs>
          </section>

          <section id='sdk' className='scroll-mt-24 space-y-4'>
            <h2 className='text-xl font-semibold'>{t('SDK setup')}</h2>
            <p className='text-muted-foreground text-sm'>
              {t(
                'Install the OpenAI Python SDK and reuse the same API key and model ID.'
              )}
            </p>
            <CodeExample
              label='Python · OpenAI SDK'
              code={`# pip install openai\n${sdkExample}`}
            />
            <ul className='text-muted-foreground list-disc space-y-2 pl-5 text-sm leading-relaxed'>
              <li>
                <strong className='text-foreground'>Responses</strong>{' '}
                {t('Use the same OpenAI client.')}
                <code>client.responses.create(model=..., input=...)</code>
              </li>
              <li>
                <strong className='text-foreground'>Claude</strong>{' '}
                <code>Anthropic(base_url=..., api_key=...)</code>
                {t('Use the base URL above and your JacKey key.')}
                <code>client.messages.create()</code>
              </li>
              <li>
                <strong className='text-foreground'>Gemini</strong> Google Gen
                AI SDK{' '}
                <code>
                  http_options=
                  {JSON.stringify({
                    base_url: apiOrigin,
                    api_version: 'v1beta',
                  })}
                </code>{' '}
              </li>
            </ul>
          </section>

          <section id='errors' className='scroll-mt-24 space-y-4'>
            <h2 className='text-xl font-semibold'>{t('Common errors')}</h2>
            <dl className='divide-y rounded-xl border text-sm'>
              {[
                [
                  '401',
                  t('Check your JacKey key and the authentication header.'),
                ],
                [
                  '403',
                  t('Check model access, account permissions and allowed IPs.'),
                ],
                [
                  '404',
                  t('Check the model ID and path for a duplicated /v1/v1.'),
                ],
                [
                  '429',
                  t(
                    'Check rate limits and upstream quotas. Reduce concurrency before retrying.'
                  ),
                ],
              ].map(([status, message]) => (
                <div key={status} className='flex gap-4 px-4 py-3'>
                  <dt className='font-mono font-semibold'>{status}</dt>
                  <dd className='text-muted-foreground'>{message}</dd>
                </div>
              ))}
            </dl>
            <Button
              variant='outline'
              render={<a href='mailto:howard.lyh@outlook.com' />}
            >
              {t('Contact support')} <ArrowUpRight aria-hidden='true' />
            </Button>
          </section>
        </article>
      </div>
    </PublicLayout>
  )
}
