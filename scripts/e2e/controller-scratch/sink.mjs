// sink.mjs is the scratch alert sink controller-scratch.sh runs: the deployment repository's
// alert sink, the njs module alertSinkJS of envoy-cluster/alertsink.go, served on the Slack route's
// location as alertSinkNginxConf configures it, with three changes of place and none of code:
//
//   - nginx is node: each POST to /slack is one request object `r` with the fields the module reads
//     (requestText, uri, variables, headersIn, log, error, return), as the suite's own fakes.mjs
//     builds it, and the module's `slack` is called with it;
//   - the claim store is the suite's own Cloud Storage double (fakes.mjs's world), in memory, so no
//     production claim is read or written; its clock is the wall clock;
//   - Slack is real, and only for the scratch channel: chat.postMessage and chat.update to
//     CONTROLLER_SCRATCH_SLACK_CHANNEL alone, at most SINK_POSTS posts, each update of a post this
//     process made, and any other Slack call refused before it is sent. With SINK_SLACK=fake the
//     suite's own Slack double answers instead and nothing leaves the process.
//
// The module, fakes.mjs and the commit they came from are named by the caller (SINK_MODULE,
// SINK_FAKES). The Slack token is LEGION_SLACK_BOT_TOKEN in this process's environment alone, which
// agent-secrets puts there; it is handed to the module as SLACK_BOT_TOKEN, as the sink's container
// is given it, and never printed or written. SINK_LOG names the JSON lines file of every delivery
// and every Slack call: its method, channel, answer and ts, never a header.
import {appendFileSync, writeFileSync} from 'node:fs';
import {createServer} from 'node:http';

const need = (name) => {
    const value = process.env[name];
    if (!value) {
        console.error('sink: ' + name + ' is required');
        process.exit(2);
    }
    return value;
};
const channel = need('CONTROLLER_SCRATCH_SLACK_CHANNEL');
const channelName = need('CONTROLLER_SCRATCH_SLACK_CHANNEL_NAME');
const logFile = need('SINK_LOG');
const readyFile = need('SINK_READY');
const slackMode = process.env.SINK_SLACK === 'fake' ? 'fake' : 'real';
const postsAllowed = Number(process.env.SINK_POSTS || '1');
// The caller supplies the private scratch channel's Slack id, or, with the double, an id that
// names none. Every Slack call below is held to that input.
if (!/^[CG][A-Z0-9]+$/.test(channel)) {
    console.error('sink: CONTROLLER_SCRATCH_SLACK_CHANNEL must be the private scratch channel id (C…)');
    process.exit(2);
}

const record = (fields) => appendFileSync(logFile, JSON.stringify({at: new Date().toISOString(), ...fields}) + '\n');

const {newWorld} = await import(need('SINK_FAKES'));
const realNow = Date.now;
const world = newWorld();
// newWorld puts the double's clock and fake credentials in place; the run keeps the double's
// storage, metadata server and listener, and the wall clock.
Date.now = realNow;
world.clock = {get now() { return realNow(); }};
const doubled = globalThis.ngx.fetch;
if (slackMode === 'real') {
    process.env.SLACK_BOT_TOKEN = need('LEGION_SLACK_BOT_TOKEN');
}
const posted = [];

async function slack(url, opts) {
    const method = url.slice('https://slack.com/api/'.length);
    let body;
    try {
        body = JSON.parse(opts.body);
    } catch {
        body = {};
    }
    const refuse = (why) => {
        record({event: 'slack-refused', method, channel: body.channel || '', why});
        throw new Error('the scratch sink refused ' + method + ': ' + why);
    };
    if (body.channel !== channel) {
        refuse('it names channel ' + JSON.stringify(body.channel) + ', and the run posts to ' + channel + ' alone');
    }
    if (method === 'chat.postMessage') {
        if (body.thread_ts !== undefined && !posted.includes(body.thread_ts)) {
            refuse('a reply in a thread this run did not post');
        }
        if (body.thread_ts === undefined && posted.length >= postsAllowed) {
            refuse('the run posted ' + posted.length + ' of the ' + postsAllowed + ' it may');
        }
    } else if (method === 'chat.update') {
        if (!posted.includes(body.ts)) {
            refuse('an update of ' + body.ts + ', which this run did not post');
        }
    } else {
        refuse('the run calls chat.postMessage and chat.update alone');
    }
    let answer;
    let status;
    if (slackMode === 'fake') {
        const reply = await doubled(url, opts);
        status = reply.status;
        answer = await reply.json();
    } else {
        const reply = await fetch(url, {method: 'POST', headers: opts.headers, body: opts.body});
        status = reply.status;
        answer = await reply.json().catch(() => ({}));
    }
    if (method === 'chat.postMessage' && answer.ok === true && body.thread_ts === undefined) {
        posted.push(answer.ts);
    }
    record({event: 'slack', mode: slackMode, method, channel: body.channel, status, ok: answer.ok === true,
        error: answer.error || '', ts: answer.ts || body.ts || '', thread_ts: body.thread_ts || '',
        text: typeof body.text === 'string' ? body.text.split('\n')[0].slice(0, 300) : ''});
    const text = JSON.stringify(answer);
    return {status, text: async () => text, json: async () => answer};
}

globalThis.ngx = {
    fetch: (url, opts) => {
        if (url.startsWith('https://slack.com/api/')) {
            return slack(url, opts || {});
        }
        if (url.startsWith(process.env.LISTENER_PUBLISH_URL || '\0')) {
            record({event: 'listener-refused', url});
            throw new Error('the Slack route publishes nothing to Envoy');
        }
        return doubled(url, opts || {});
    },
};

const sinkModule = (await import(need('SINK_MODULE'))).default;
// The module uses channelName to label the route in its counts and notices (slackRouteOf).
// alert_dashboard is a placeholder: the module reads it only as the link its daily digest line ends
// with, so any text serves.
const variables = {slack_channel: channel, alert_channel: channelName, alert_route: 'slack',
    alert_dashboard: 'https://dashboards.internal.example/legion-alerts'};

// njs reads a request header by its name in any case; the push writes them as Pub/Sub does.
const headerNames = ['X-Goog-Pubsub-Message-Id', 'X-Goog-Pubsub-Publish-Time', 'X-Goog-Pubsub-Subscription-Name', 'origin'];

const server = createServer((req, res) => {
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', async () => {
        if (req.method !== 'POST' || req.url !== '/slack') {
            res.writeHead(404).end();
            return;
        }
        const headersIn = {};
        for (const name of headerNames) {
            const value = req.headers[name.toLowerCase()];
            if (value !== undefined) {
                headersIn[name] = value;
            }
        }
        const r = {
            requestText: Buffer.concat(chunks).toString('utf8'),
            uri: '/slack',
            variables: {...variables},
            headersIn,
            status: 0,
            logs: [],
            errors: [],
            log(m) { this.logs.push(m); },
            error(m) { this.errors.push(m); },
            return(code) { this.status = code; },
        };
        try {
            await sinkModule.slack(r);
        } catch (err) {
            r.errors.push('the module threw: ' + err);
            r.status = 500;
        }
        const statusCode = r.status || 500;
        record({event: 'delivery', message_id: headersIn['X-Goog-Pubsub-Message-Id'] || '', status: statusCode,
            body: r.requestText.slice(0, 2000), logs: r.logs, errors: r.errors});
        res.writeHead(statusCode).end();
    });
});

server.listen(0, '127.0.0.1', () => {
    const {port} = server.address();
    writeFileSync(readyFile, JSON.stringify({url: 'http://127.0.0.1:' + port + '/slack', slack: slackMode, pid: process.pid}));
    record({event: 'ready', port, slack: slackMode, channel});
});
for (const signal of ['SIGTERM', 'SIGINT']) {
    process.on(signal, () => server.close(() => process.exit(0)));
}
