using System.Net.Http;
static class FixtureRunner
{
    public static void Run()
    {
        using var handler = new HttpClientHandler { AllowAutoRedirect = false, UseProxy = false, UseCookies = false, UseDefaultCredentials = false, Credentials = null };
        using var health = new HttpClient(handler);
        health.GetAsync("https://api.github.com/").GetAwaiter().GetResult();
    }
}
