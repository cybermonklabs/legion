// DERIVED FIXTURE SOURCE ONLY. No real Runner build or execution is asserted.
using System.Net.Http;
class FixtureRunner { static void Health(HttpClient anonymous) { anonymous.GetAsync("https://api.github.com/rate_limit").GetAwaiter().GetResult(); } }
