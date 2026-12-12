-- the day's mart per vendor and borough, in the DuckLake, from the intermediate table and the zones
{{ config(materialized='table', database='taxi', schema='marts', alias='daily_' ~ var('runner')) }}
select t.day, t.vendor, z.Borough as borough, count(*) as trips, sum(t.fare_amount) as fares
from {{ ref('stg_trips') }} t
join taxi.zones z on t.zone = z.LocationID
group by all
