using System.Net.Http;
static class FixtureRunner
{
    static readonly HttpClient health = new HttpClient();
    public static void Run()
    {
        health.GetAsync("https://api.github.com/").GetAwaiter().GetResult();
    }
}
